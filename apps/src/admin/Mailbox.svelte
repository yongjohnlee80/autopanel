<script>
  // One mailbox: what is known of it, the app passwords its devices sign in with, and
  // what can be changed of it. Its app passwords are asked for when it is chosen.
  import { onMount, untrack } from 'svelte';
  import Ask from './Ask.svelte';
  import Facts from './Facts.svelte';
  import Once from './Once.svelte';
  import User from './User.svelte';
  import { addresses, changes, needsCode, settle } from './change.js';
  import { forwards, Reads } from './look.js';

  let { session, fresh, speech, box: a, may, users, changed, tell } = $props();
  const { t, say, date } = $derived(speech);
  const address = untrack(() => a.address);
  const LIST = 'mail.apppassword.list';
  let seen = $state(0);
  const reads = new Reads((verb, param) => session.call(verb, param), () => seen++);
  const apps = $derived((seen, reads.of(LIST)));
  const can = $derived(changes(a, may, users));

  let ask = $state.raw(null); // the question that is open: {act, …}
  let typed = $state('');
  let keep = $state(true);
  let once = $state.raw(null); // a new app password, while its secret is shown

  const list = () => may.has(LIST) && reads.read(LIST, { address });
  onMount(() => {
    list();
    return () => reads.clear();
  });

  const BEGIN = { also: () => (a.aliases ?? []).join('\n'), to: () => [].concat(a.forward?.to ?? []).join('\n'), give: () => users?.[0] ?? '' };
  function begin(act, more = {}) {
    tell('');
    typed = BEGIN[act]?.() ?? '';
    keep = a.forward?.keep ?? true;
    ask = { act, ...more };
  }

  // What was done is said, and the accounts are read again: also after a failure that
  // leaves open whether it was done.
  async function make(verb, param, words) {
    try {
      await session.call(verb, param);
    } catch (e) {
      changed();
      throw e;
    }
    ask = null;
    tell(words);
    await changed();
  }
  const set = (param, words) => make('mail.account.set', { address, ...param }, words);

  const DO = {
    also: () => set({ aliases: addresses(typed) }, t('also_set', { address })),
    to: () => set({ forward: { to: addresses(typed), keep } }, t(!typed.trim() ? 'to_none' : a.disabled ? 'to_set_off' : 'to_set', { address, to: addresses(typed).join(', ') })),
    give: () => make('mail.account.join', { address, user: typed.trim() }, t('given', { address, user: typed.trim() })),
    take: () => make('mail.account.unjoin', { id: ask.id }, t('taken', { address })),
    disable: () => set({ disabled: true }, t('now_disabled', { address })),
    stop: () => set({ disabled: true }, t('now_stopped', { address })), // the same again, which stops what goes on
    enable: () => set({ disabled: false }, t('now_enabled', { address })),
    app: async () => {
      const device = typed.trim();
      try {
        once = { device, made: await session.call('mail.apppassword.add', { address, description: device }) };
        ask = null;
      } finally {
        list();
      }
    },
    revoke: async () => {
      const { app } = ask;
      try {
        await session.call('mail.apppassword.revoke', { address, id: app.id });
        ask = null;
        tell(t('app_revoked', { name: app.description }));
      } finally {
        list();
      }
    },
  };

  async function settled(signedIn) {
    const { device, made } = once;
    const { key } = await settle((verb, param) => session.call(verb, param), address, made.id, signedIn);
    once = null;
    tell(t(key, { name: device }));
    list();
  }

  // What each question sends, for whether a fresh code goes before it.
  const SENDS = { app: ['mail.apppassword.add'], also: ['mail.account.set', { aliases: [] }], to: ['mail.account.set', { forward: {} }], give: ['mail.account.join'], enable: ['mail.account.set', { disabled: false }] };
  const needs = (act) => act in SENDS && needsCode(may.get(SENDS[act][0]), SENDS[act][1]);

  const TITLE = { app: 'app_new_for', also: 'also_of', to: 'to_from', give: 'give_whose', take: 'take_sure', disable: 'disable_sure', enable: 'enable_sure', stop: 'stop_sure', revoke: 'revoke_sure' };
  const ACT = { app: 'make', also: 'save', to: 'save', give: 'give_it', take: 'take_yes', disable: 'disable_yes', enable: 'enable_yes', stop: 'stop_yes', revoke: 'revoke_yes' };
  const until = (p) => (p.pending ? t('app_pending', { time: date(p.expires_at) }) : p.expires_at ? t('app_until', { time: date(p.expires_at) }) : t('since', { time: date(p.created_at) }));
</script>

<Facts facts={[
  [t('used'), a.hint],
  [t('belongs_to'), a.user || (a.join ? '' : t('no_user'))],
  [t('state'), a.disabled ? t('disabled') : a.join === 'broken' ? t('join_broken') : t('receives')],
  [t('aliases'), (a.aliases ?? []).join(', ')],
  [t('forwards'), forwards(a, t)],
]} />
{#if may.has(LIST)}
  <h3>{t('apps')}</h3>
  {#if apps.error}<p class="bad" role="alert">{say(apps.error)}</p>{/if}
  {#if apps.value?.length}
    <ul class="rows">
      {#each apps.value as p (p.id)}
        <li>
          <span class="name">{p.description}<span class="hint">{until(p)}</span></span>
          {#if may.has('mail.apppassword.revoke')}<span class="acts"><button class="quiet" aria-label={t('revoke_it', { name: p.description })} onclick={() => begin('revoke', { app: p })}>{t('revoke')}</button></span>{/if}
        </li>
      {/each}
    </ul>
  {:else if apps.value}
    <p class="hint">{t('apps_none')}</p>
  {:else if apps.busy}
    <p class="hint">{t('reading')}</p>
  {/if}
{/if}
{#if can.length}
  <p class="acts do">
    {#each can as act (act === 'enable' ? 'disable' : act)}
      <button class="quiet" onclick={() => begin(act, { id: a.join_id, user: a.user })}>{act === 'take' && a.user ? t('take_from', { user: a.user }) : t(`do_${act}`)}</button>
    {/each}
  </p>
{/if}

{#if ask}
  {#key ask}
    <Ask {session} {speech} title={t(TITLE[ask.act], { address, name: ask.app?.description ?? '' })} act={t(ACT[ask.act])} yes={['take', 'disable', 'stop', 'revoke'].includes(ask.act)}
      {fresh} needs={needs(ask.act)} done={DO[ask.act]} close={() => (ask = null)}>
      {#if ask.act === 'app'}
        <label>{t('device')}<input bind:value={typed} required maxlength="64" autocomplete="off" spellcheck="false"></label>
      {:else if ask.act === 'also'}
        <label>{t('one_a_line')}<textarea class="few" bind:value={typed} autocapitalize="none" spellcheck="false"></textarea></label>
      {:else if ask.act === 'to'}
        <label>{t('send_to')} <span class="hint">{t('send_to_hint')}</span>
          {#if a.forward_max > 1}<textarea class="few" bind:value={typed} autocapitalize="none" spellcheck="false"></textarea>
          {:else}<input bind:value={typed} maxlength="254" inputmode="email" autocomplete="off" autocapitalize="none" spellcheck="false">{/if}
        </label>
        <label class="tick"><input type="checkbox" bind:checked={keep}>{t('keep_copy')}</label>
        {#if !keep}<p>{t('keep_none')}</p>{/if}
      {:else if ask.act === 'give'}
        <User {speech} {users} bind:value={typed} />
      {:else}
        <p>{t({ take: 'take_why', disable: a.forward_other ? 'disable_why_other' : 'disable_why', enable: 'enable_why', stop: a.forward_other ? 'stop_why_other' : 'stop_why', revoke: 'revoke_why' }[ask.act])}</p>
        {#if ask.act !== 'enable' || a.forward_still}<!-- nothing begins again -->
        {:else if a.forward_other}<p>{t('enable_other')}</p>
        {:else if a.forward}<p>{t('enable_to', { to: [].concat(a.forward.to).join(', ') })}</p>{/if}
      {/if}
    </Ask>
  {/key}
{/if}
{#if once}{#key once.made.id}<Once {speech} {...once} {settled} />{/key}{/if}
