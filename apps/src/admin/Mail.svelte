<script>
  import { failure, freeUsers, makeMailbox, needsCode } from './change.js';
  import { accountRows, mailWord, recordsWords } from './look.js';
  import Ask from './Ask.svelte';
  import Mailbox from './Mailbox.svelte';
  import Pair from './Pair.svelte';
  import User from './User.svelte';

  let { speech, of, may, session, again, fresh } = $props();
  const { t, size, date } = $derived(speech);
  const mail = $derived(of('mail.status').value);
  const queue = $derived(of('mail.queue').value);
  const records = $derived(mail ? recordsWords(mail).map(([word, n]) => t(word, { n })).join('; ') : '');
  const used = (a) => (a.quota ? t('of', { some: size(a.used), all: size(a.quota) }) : size(a.used));
  const rows = $derived(accountRows(of('mail.account.list').value, of('mail.account.joins').value).map((a) => ({ ...a, name: a.address, hint: used(a), end: a.disabled ? t('disabled') : a.user })));
  const users = $derived(freeUsers(of('auth.user.list').value, of('mail.account.joins').value));

  let on = $state(null); // the chosen mailbox's address
  let told = $state.raw({ words: '', bad: false }); // what came of the last change
  const tell = (words, bad = false) => (told = { words, bad });
  const changed = () => again(['mail.account.list', 'mail.account.joins']);

  let asking = $state(false); // for a new mailbox
  let address = $state('');
  let user = $state('');

  function begin() {
    tell('');
    address = user = '';
    asking = true;
  }

  async function make() {
    const whose = user.trim();
    let made;
    try {
      made = await makeMailbox((verb, param) => session.call(verb, param), address.trim(), whose);
    } catch (e) {
      changed();
      throw e;
    }
    asking = false;
    const { given } = made;
    if (given.name === 'app.fresh_code') fresh.over(); // it ran out between the two
    if (given instanceof Error) tell(t('made_not_given', { address: made.address, user: whose, why: failure(speech, given) }), true);
    else tell(t(given ? 'made_given' : 'made', { address: made.address, user: given }));
    await changed();
    on = made.address;
  }
</script>

{#if mail && !mail.set_up}
  <p class="empty">{t('mail_none')}</p>
{:else if mail}
  <div class="figs">
    <div><span>{t('mail_server')}</span><b>{t(mailWord(mail, of('services.list').value))}</b><span>{mail.host}</span></div>
    <div><span>{t('domains')}</span><b>{mail.domains.length ? mail.domains.join(', ') : t('none')}</b><span>{records}</span></div>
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
  <div class="top sec">
    <h2>{t('accounts')}</h2>
    {#if may.has('mail.account.add') && of('mail.account.list').value}<span class="when"><button onclick={begin}>{t('new_box')}</button></span>{/if}
  </div>
  <p class={told.bad ? 'bad' : 'told'} role="status">{told.words}</p>
  {#if rows.length}
    <Pair {speech} {rows} label={t('accounts')} choose={t('choose_account')} bind:on>
      {#snippet details(a)}
        {#key a.address}<Mailbox {session} {fresh} {speech} box={a} {may} {users} {changed} {tell} />{/key}
      {/snippet}
    </Pair>
  {:else if of('mail.account.list').value}
    <p class="empty">{t('no_accounts')}</p>
  {/if}
{/if}

{#if asking}
  <Ask {session} {speech} title={t('new_box')} act={t('make')} {fresh} needs={Boolean(user.trim()) && needsCode(may.get('mail.account.join'))} done={make} close={() => (asking = false)}>
    <label>{t('address')}<input bind:value={address} required maxlength="254" inputmode="email" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="name@{mail.domains[0] ?? 'example.com'}"></label>
    {#if may.has('mail.account.join')}<User {speech} {users} none={t('nobody_yet')} bind:value={user} />{/if}
  </Ask>
{/if}
