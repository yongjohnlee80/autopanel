<script>
  import { attention, MARKS, mailWord, pathOf, stackState } from './look.js';

  let { speech, router, of, may } = $props();
  const { t, size } = $derived(speech);
  const v = (verb) => of(verb).value;

  const mail = $derived(v('mail.status'));
  const needs = $derived(attention({ checks: v('sys.checks'), stacks: v('services.list'), queue: mail?.set_up ? v('mail.queue') : null }));
  // Nothing may be called well that was not read.
  const known = $derived(['sys.checks', 'services.list'].every((x) => !may.has(x) || (v(x) !== undefined && !of(x).error)));
  const metrics = $derived(v('sys.metrics'));
  const host = $derived(metrics?.host);
  const update = $derived(v('sys.update.get'));
  const stacks = $derived(v('services.list'));
  const well = $derived((stacks ?? []).filter((s) => !['bad', 'warn'].includes(stackState(s).mark)).length);
  const certs = $derived(v('certs.list'));
  const good = $derived((certs ?? []).filter((c) => ['ok', 'due'].includes(c.state)).length);
  const spent = $derived((certs ?? []).filter((c) => c.state === 'expired').length);
  const number = (n) => new Intl.NumberFormat(speech.lang, { maximumFractionDigits: 2 }).format(n);
  const title = (n) => {
    if (n.kind === 'check') return speech.has(`check.${n.key}`) ? t(`check.${n.key}`, { detail: n.detail }) : `${n.id} ${n.detail}`;
    if (n.kind === 'queue') return t('need_queue', { n: n.n });
    if (n.word === 'unknown') return t('need_unknown', { name: n.name });
    return n.word === 'not_well' ? t('need_stack', { name: n.name, n: n.n, all: n.all }) : t('need_incomplete', { name: n.name });
  };
  const more = (n) => (n.kind === 'check' ? (speech.has(`advice.${n.key}`) ? t(`advice.${n.key}`) : '') : n.kind === 'queue' ? n.why : '');
</script>

{#snippet line(n)}
  <span class="mk {n.mark}" aria-hidden="true">{MARKS[n.mark]}</span>
  <span class="name">{title(n)}{#if more(n)}<span class="hint">{more(n)}</span>{/if}</span>
  <span class="end">{n.page && may ? t(n.page) : ''}</span>
{/snippet}

{#snippet figure(what, value, under)}
  <div><span>{what}</span><b>{value}</b>{#if under}<span>{under}</span>{/if}</div>
{/snippet}

<h2 class="sec">{t('needs_you')}</h2>
{#if needs.length}
  <ul class="rows">
    {#each needs as n, i (i)}
      <li>{#if n.page}<a class="row" href={pathOf(n.page)} onclick={router.click}>{@render line(n)}</a>{:else}<div class="row">{@render line(n)}</div>{/if}</li>
    {/each}
  </ul>
{:else if known}
  <p class="hint">{t('all_well')}</p>
{/if}

{#if host}
  <h2 class="sec">{t('this_server')}</h2>
  <div class="figs">
    {@render figure(t('load', { n: metrics.activity.cpus }), number(host.load.one), t('up_days', { n: Math.floor(metrics.activity.uptime / 86400) }))}
    {@render figure(t('memory'), t('of', { some: size(host.mem_total - host.mem_available), all: size(host.mem_total) }))}
    {@render figure(t('disk'), t('of', { some: size(host.disk_total - host.disk_free), all: size(host.disk_total) }), t('disk_which'))}
    {@render figure(t('gate'), metrics.gate.running ? t('running') : t('down'), t('requests', { n: metrics.https_requests }))}
  </div>
{/if}

<h2 class="sec">AutoPanel</h2>
<div class="figs">
  {#if v('sys.status')}{@render figure(t('version'), v('sys.status').version, update?.newer ? t('newer', { version: update.newest }) : update?.newest && !update.error ? t('newest') : '')}{/if}
  {#if stacks}{@render figure(t('stacks'), t('well_of', { n: well, all: stacks.length }))}{/if}
  {#if mail}{@render figure(t('mail'), t(mailWord(mail, stacks)), mail.set_up ? mail.host : '')}{/if}
  {#if certs}{@render figure(t('certificates'), t('good_of', { n: good, all: certs.length }), spent ? t('expired_n', { n: spent }) : '')}{/if}
</div>
