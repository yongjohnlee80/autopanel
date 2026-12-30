<script>
  // Whom a folder or a file of one's own is shared with, and how. A member is
  // named: the page has no list of who has an account here, and offers none.
  import { onMount, untrack } from 'svelte';

  let { session, speech, call, question } = $props();
  const { entry, close } = untrack(() => question);
  const { t, say } = $derived(speech);
  let shares = $state(null);
  let member = $state('');
  let access = $state('read');
  let busy = $state(false);
  let failed = $state('');
  let told = $state('');

  async function read() {
    try {
      shares = await call('drive.share.list', { id: entry.id });
    } catch (e) {
      failed = say(e);
    }
  }

  // After every change the list is asked for again: it shows what the core has.
  async function set(name, how, words) {
    if (busy) return false;
    busy = true;
    failed = told = '';
    try {
      await call('drive.share.set', { id: entry.id, member: name, access: how });
      told = words;
      await read();
      return true;
    } catch (e) {
      failed = say(e);
      return false;
    } finally {
      busy = false;
    }
  }

  async function change(share, select) {
    const { value } = select;
    // Refused, it shows again what is so.
    if (!(await set(share.member, value, t(value === 'write' ? 'shared_write' : 'shared_read', { name: share.member })))) select.value = share.access;
  }

  async function add(e) {
    e.preventDefault();
    const name = member.trim();
    if (await set(name, access, t(access === 'write' ? 'shared_write' : 'shared_read', { name }))) member = '';
  }

  onMount(() => session.onBack(() => {
    failed = '';
    return read();
  }));

  const open = (node) => untrack(() => {
    read();
    node.showModal();
  });
</script>

<dialog {@attach open} onclose={close} aria-labelledby="share-title">
  <h2 id="share-title">{t('share_it', { name: entry.name })}</h2>
  <p class="hint">{t(entry.kind === 'folder' ? 'share_why_folder' : 'share_why_file')}</p>
  {#if shares?.length}
    <ul class="rows pick">
      {#each shares as s (s.member)}
        <li>
          <span class="name"><bdi>{s.member}</bdi></span>
          <span class="acts">
            <select aria-label={t('access_of', { name: s.member })} disabled={busy} value={s.access} onchange={(e) => change(s, e.currentTarget)}>
              <option value="read">{t('may_read')}</option>
              <option value="write">{t('may_write')}</option>
            </select>
            <button class="quiet" disabled={busy} aria-label={t('unshare_it', { name: s.member })} onclick={() => set(s.member, 'none', t('unshared', { name: s.member }))}>{t('unshare')}</button>
          </span>
        </li>
      {/each}
    </ul>
  {:else if shares}
    <p>{t('shared_with_none')}</p>
  {:else if !failed}
    <p class="hint" aria-live="polite">{t('reading')}</p>
  {/if}
  <form onsubmit={add}>
    <label>{t('share_member')} <span class="hint">{t('share_member_hint')}</span>
      <input bind:value={member} required maxlength="32" autocomplete="off" autocapitalize="none" spellcheck="false">
    </label>
    <label>{t('share_access')}
      <select bind:value={access}>
        <option value="read">{t('may_read')}</option>
        <option value="write">{t('may_write')}</option>
      </select>
    </label>
    <p class="gone" aria-live="polite">{told}</p>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class="acts">
      <button type="button" class="quiet" onclick={close}>{t('close')}</button>
      <button disabled={busy}>{t('share')}</button>
    </p>
  </form>
</dialog>
