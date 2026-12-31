<script>
  // Where to move an entry: the folders are walked, beginning where it is. An
  // entry of another member's stays under the folder that was shared.
  import { onMount, untrack } from 'svelte';
  import { Folder } from './folder.js';
  import Folders from './Folders.svelte';

  let { session, speech, call, question, from } = $props();
  // Its own question, taken once: a property is read anew each time, and the page
  // may have another question by then, or none.
  const { entry, done, close } = untrack(() => question);
  const { t, say } = $derived(speech);
  let seen = $state(0);
  const folder = new Folder((verb, param) => call(verb, param), () => seen++);
  const list = $derived((seen, { at: folder.at, path: folder.path, state: folder.state, error: folder.error, next: folder.next, folders: folder.nodes.filter((n) => n.kind === 'folder' && n.id !== entry.id && (n.mine || n.write)) }));
  const start = untrack(() => from.at(-1)?.id ?? 0);
  let busy = $state(false);
  let failed = $state('');

  onMount(() => session.onBack(() => {
    failed = '';
    return folder.again();
  }));

  // Once: what the first list changes must not open it again.
  const open = (node) => untrack(() => {
    folder.open({ of: '', folder: start });
    node.showModal();
  });

  async function here() {
    if (busy) return;
    busy = true;
    failed = '';
    try {
      await done(folder.at.folder);
      close();
    } catch (e) {
      failed = say(e);
      busy = false;
    }
  }
</script>

<dialog {@attach open} onclose={close} aria-labelledby="move-title">
  <h2 id="move-title">{t('move_it', { name: entry.name })}</h2>
  <Folders {speech} {folder} {list} own={entry.mine} />
  {#if failed}<p class="bad" role="alert">{failed}</p>{/if}
  <p class="acts">
    <button class="quiet" onclick={close}>{t('cancel')}</button>
    <button disabled={busy || list.state !== 'read' || list.at.folder === start} onclick={here}>{t('move_here')}</button>
  </p>
</dialog>
