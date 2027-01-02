<script>
  import { stackState, wellness } from './look.js';
  import Facts from './Facts.svelte';
  import Pair from './Pair.svelte';

  let { speech, of } = $props();
  const { t, size, date } = $derived(speech);
  const word = (s, is) => (is.word === 'not_well' ? t('not_well', { n: is.bad, all: is.all }) : t(speech.has(is.word) ? is.word : 'changing'));
  const rows = $derived((of('services.list').value ?? []).map((s) => {
    const is = stackState(s);
    return { id: s.name, stack: s, mark: is.mark, name: s.name, hint: (s.containers ?? []).map((c) => c.service).join(', '), end: word(s, is) };
  }));
  const how = (c) => ({ stopped: t('stopped_by'), well: t('running'), unknown: t('unknown'), bad: c.active === 'active' ? t('unhealthy') : t('down') })[wellness(c)];
</script>

{#if rows.length}
  <Pair {speech} {rows} label={t('stacks')} choose={t('choose_stack')}>
    {#snippet details({ stack: s, end })}
      <Facts facts={[
        [t('state'), end],
        [t('runs_as'), s.user],
        [t('definition'), s.changed ? t('def_changed') : t('def_same')],
        [t('came_from'), s.source?.path],
        [t('last_deploy'), s.deploy?.why || s.deploy?.outcome],
      ]} />
      <h3>{t('containers')}</h3>
      <ul class="rows">
        {#each s.containers ?? [] as c (c.service)}
          <li>
            <span class="name">{c.service}<span class="hint">{c.image}</span></span>
            <span class="end" class:bad={wellness(c) === 'bad'}>{how(c)}<br>{#if wellness(c) === 'well'}{size(c.memory_bytes)}{:else if c.restarts}{t('restarts', { n: c.restarts })}{/if}</span>
            {#if c.since && wellness(c) === 'well'}<span class="hint since">{t('since', { time: date(c.since) })}</span>{/if}
          </li>
        {/each}
      </ul>
    {/snippet}
  </Pair>
{:else if of('services.list').value}
  <p class="empty">{t('no_stacks')}</p>
{/if}
