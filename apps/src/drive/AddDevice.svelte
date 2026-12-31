<script>
  // A new device: its name, what it may open and do, for how long; and the
  // member's passphrase again, for this makes a way into their drive.
  import { onMount, untrack } from 'svelte';
  import { Folder } from './folder.js';
  import Folders from './Folders.svelte';

  let { session, speech, call, done, close } = $props();
  const { t, say } = $derived(speech);
  let name = $state('');
  let one = $state(false); // one folder alone
  let write = $state(true);
  let days = $state(0);
  let passphrase = $state('');
  let busy = $state(false);
  let failed = $state('');
  let needs = $state(false); // it was sent with no folder chosen

  let seen = $state(0);
  const folder = new Folder((verb, param) => call(verb, param), () => seen++);
  const list = $derived((seen, { at: folder.at, path: folder.path, state: folder.state, error: folder.error, next: folder.next, folders: folder.nodes.filter((n) => n.kind === 'folder') }));
  const chosen = $derived(list.at.folder ? list.path.at(-1) : undefined);

  onMount(() => session.onBack(() => {
    failed = '';
    if (one) return folder.again();
  }));

  const open = (node) => node.showModal();

  function which(e) {
    one = e.currentTarget.value === 'one';
    if (one) folder.open({ of: '', folder: 0 });
  }

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    failed = '';
    if (one && !chosen) {
      needs = true;
      return;
    }
    busy = true;
    try {
      await done({ name: name.trim(), folder: one ? chosen.id : undefined, write, days: days || undefined, passphrase });
    } catch (err) {
      failed = say(err);
      busy = false;
      passphrase = '';
    }
  }
</script>

<dialog {@attach open} onclose={close} aria-labelledby="dev-title">
  <h2 id="dev-title">{t('dev_add')}</h2>
  <form onsubmit={submit}>
    <!-- svelte-ignore a11y_autofocus -->
    <label>{t('dev_name')} <span class="hint">{t('dev_name_hint')}</span>
      <input bind:value={name} required maxlength="64" autocomplete="off" spellcheck="false" autofocus>
    </label>
    <label>{t('dev_opens')}
      <select onchange={which}>
        <option value="all">{t('dev_all')}</option>
        <option value="one">{t('dev_one')}</option>
      </select>
    </label>
    {#if one}
      <div>
        <Folders {speech} {folder} {list} shared />
        {#if needs && !chosen}<p class="bad" role="alert">{t('dev_choose')}</p>
        {:else}<p class="hint" aria-live="polite">{chosen ? t('dev_only', { name: chosen.name }) : t('dev_choose')}</p>{/if}
      </div>
    {/if}
    <div class="two">
      <label>{t('dev_may')}
        <select bind:value={write}>
          <option value={true}>{t('dev_may_write')}</option>
          <option value={false}>{t('dev_may_read')}</option>
        </select>
      </label>
      <label>{t('dev_works')}
        <select bind:value={days}>
          <option value={0}>{t('dev_until')}</option>
          <option value={30}>{t('dev_month')}</option>
          <option value={365}>{t('dev_year')}</option>
        </select>
      </label>
    </div>
    <label>{t('dev_pass')} <span class="hint">{t('dev_pass_hint')}</span>
      <input type="password" bind:value={passphrase} required autocomplete="current-password">
    </label>
    {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
    <p class="acts">
      <button type="button" class="quiet" onclick={close}>{t('cancel')}</button>
      <button disabled={busy}>{t('add')}</button>
    </p>
  </form>
</dialog>
