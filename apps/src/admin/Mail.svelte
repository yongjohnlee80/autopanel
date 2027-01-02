<script>
  import { accountRows, mailWord } from './look.js';
  import Facts from './Facts.svelte';
  import Pair from './Pair.svelte';

  let { speech, of } = $props();
  const { t, size, date } = $derived(speech);
  const mail = $derived(of('mail.status').value);
  const queue = $derived(of('mail.queue').value);
  const wrong = $derived((mail?.records_not_ok ?? []).reduce((n, r) => n + r.count, 0));
  const used = (a) => (a.quota ? t('of', { some: size(a.used), all: size(a.quota) }) : size(a.used));
  const rows = $derived(accountRows(of('mail.account.list').value, of('mail.account.joins').value).map((a) => ({ ...a, name: a.address, hint: used(a), end: a.disabled ? t('disabled') : a.user })));
</script>

{#if mail && !mail.set_up}
  <p class="empty">{t('mail_none')}</p>
{:else if mail}
  <div class="figs">
    <div><span>{t('mail_server')}</span><b>{t(mailWord(mail, of('services.list').value))}</b><span>{mail.host}</span></div>
    <div><span>{t('domains')}</span><b>{mail.domains.length ? mail.domains.join(', ') : t('none')}</b><span>{wrong ? t('records_wrong', { n: wrong }) : t('records_ok')}</span></div>
    {#if queue}<div><span>{t('waiting')}</span><b>{t(queue.more ? 'messages_more' : 'messages', { n: queue.waiting })}</b><span>{queue.failing ? t('refused_now', { n: queue.failing }) : ''}</span></div>{/if}
  </div>
  {#if queue?.sample?.length}
    <h2 class="sec">{t('refused')}</h2>
    <ul class="rows">
      {#each queue.sample as q, i (i)}
        <li>
          <span class="name">{t(q.others ? 'from_to_more' : 'from_to', { from: q.from, to: q.to, n: q.others })}<span class="hint">{t('tries', { n: q.attempts })}{#if q.next_at}{' '}{t('next_try', { time: date(q.next_at) })}{/if}</span></span>
          <span class="end">{q.why}</span>
        </li>
      {/each}
    </ul>
  {/if}
  <h2 class="sec">{t('accounts')}</h2>
  {#if rows.length}
    <Pair {speech} {rows} label={t('accounts')} choose={t('choose_account')}>
      {#snippet details(a)}
        <Facts facts={[
          [t('used'), a.hint],
          [t('belongs_to'), a.user || (a.join ? '' : t('no_user'))],
          [t('state'), a.disabled ? t('disabled') : a.join === 'broken' ? t('join_broken') : t('receives')],
          [t('aliases'), (a.aliases ?? []).join(', ')],
          [t('forwards'), a.forward_other ? t('forward_other') : a.forward ? [].concat(a.forward.to).join(', ') : ''],
        ]} />
      {/snippet}
    </Pair>
  {:else if of('mail.account.list').value}
    <p class="empty">{t('no_accounts')}</p>
  {/if}
{/if}
