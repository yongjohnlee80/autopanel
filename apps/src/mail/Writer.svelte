<script>
  // A message that is being written. It saves itself a few seconds after the last
  // change; what is answered stays under it, and is not sent along.
  import { onMount, tick, untrack } from 'svelte';
  import { NotYet } from './draft.js';

  let { speech, draft, turned, quote, heading, note, said, onback, onsent, onkept, ondropped } = $props();
  const { t, say, size } = $derived(speech);

  const first = untrack(() => draft.fields); // a form is of one draft, and made anew for another
  const fields = $state({ ...first });
  let more = $state(!!(first.cc || first.bcc));
  let bad = $state.raw(null);
  let busy = $state(false); // nothing is written meanwhile: it would not be in what is kept or sent
  let going = $state(false); // it is being sent
  let picker = $state(null);
  let form = $state(null);
  const now = $derived((turned, { files: draft.files.map((f) => ({ ...f, of: f })), saving: draft.saving, saved: draft.saved, error: draft.error, dirty: draft.dirty }));
  const standing = $derived.by(() => {
    if (now.saving) return t('saving');
    return now.saved && !now.dirty ? t('saved_at', { time: new Intl.DateTimeFormat(speech.lang, { timeStyle: 'short' }).format(now.saved) }) : '';
  });
  const words = (e) => (e instanceof NotYet ? t(`not_yet.${e.key}`, e.values) : say(e));

  $effect(() => {
    for (const [k, v] of Object.entries(fields)) untrack(() => draft.write(k, v));
  });

  // Each change puts the save off, so that it is not in the way of who is writing.
  $effect(() => {
    if (!now.dirty || now.saving || now.error || busy) return;
    const wait = setTimeout(() => draft.save().catch(() => {}), 3000);
    return () => clearTimeout(wait);
  });

  // Where a person goes on: whom it is for, or the text when that is known.
  onMount(() => {
    const el = form.querySelector(fields.to ? 'textarea' : 'input');
    el.focus();
    if (el.tagName === 'TEXTAREA') el.setSelectionRange(0, 0);
  });

  async function doing(what) {
    if (busy) return;
    const was = document.activeElement;
    busy = true;
    bad = null;
    try {
      await what();
    } catch (e) {
      bad = e;
    }
    busy = going = false;
    await tick();
    if (bad && was?.isConnected) was.focus(); // a form that could not be used had lost it
  }

  const send = (e) => {
    e.preventDefault();
    doing(async () => {
      going = true;
      onsent(await draft.send());
    });
  };
  const keep = () =>
    doing(async () => {
      if (draft.empty) return onback();
      const some = ['to', 'cc', 'bcc'].some((k) => fields[k].trim());
      if (some) draft.checkPeople();
      await draft.save();
      onkept();
    });
  const drop = () => doing(async () => (await draft.drop(), ondropped()));

  function picked() {
    bad = draft.attach([...picker.files]);
    picker.value = ''; // the same file can be picked again
  }

  function dropped(e) {
    if (!e.dataTransfer?.types.includes('Files')) return;
    e.preventDefault();
    bad = draft.attach([...e.dataTransfer.files]);
  }
</script>

<!-- A file let go beside the form would be opened by the browser in the page's place. -->
<svelte:window ondragover={(e) => e.dataTransfer?.types.includes('Files') && e.preventDefault()} ondrop={(e) => e.dataTransfer?.types.includes('Files') && e.preventDefault()} />
<p class="gone" aria-live="polite">{going ? t('sending') : ''}</p>
<form class="write" bind:this={form} inert={busy} aria-busy={busy} onsubmit={send} ondragover={(e) => e.dataTransfer?.types.includes('Files') && e.preventDefault()} ondrop={dropped}>
  <div class="top">
    <h1>{t(heading)}</h1>
    <span class="hint" role="status">{going ? t('sending') : standing}</span>
  </div>
  <label>{t('to')}<input bind:value={fields.to} autocomplete="off" autocapitalize="off" spellcheck="false" inputmode="email"></label>
  {#if more}
    <label>{t('cc')}<input bind:value={fields.cc} autocomplete="off" autocapitalize="off" spellcheck="false" inputmode="email"></label>
    <label>{t('bcc')}<input bind:value={fields.bcc} autocomplete="off" autocapitalize="off" spellcheck="false" inputmode="email" aria-describedby="bcc-hint"></label>
    <span class="hint" id="bcc-hint">{t('bcc_hint')}</span>
  {/if}
  <label>{t('subject')}<input bind:value={fields.subject} maxlength="900" autocomplete="off"></label>
  <textarea bind:value={fields.text} aria-label={t('text')} dir="auto"></textarea>
  {#if note}<p class="hint">{t(note)}</p>{/if}
  {#if now.files.length}
    <ul class="files">
      {#each now.files as f (f.key)}
        <li>
          <bdi>{f.name}</bdi> <span class="hint">{size(f.size)}</span>
          {#if f.error}<span class="bad" role="alert">{f.error.name === 'mail.file_gone' || f.error.name === 'mail.no_message' ? t('file_again') : say(f.error)}</span>
          {:else if !f.upload && !f.message}<progress max="1" value={f.sent} aria-label={t('going_up', { name: f.name })}></progress>{/if}
          <button type="button" class="quiet" aria-label={t('take_out_it', { name: f.name })} onclick={() => draft.takeOut(f.of)}>{t('take_out')}</button>
        </li>
      {/each}
    </ul>
  {/if}
  {#if bad ?? now.error}<p class="bad" role="alert">{words(bad ?? now.error)}</p>{/if}
  <p class="acts">
    <button disabled={busy}>{t('send')}</button>
    <button type="button" class="quiet" onclick={() => picker.click()}>{t('attach')}</button>
    <input bind:this={picker} type="file" multiple hidden aria-label={t('attach')} onchange={picked}>
    {#if !more}<button type="button" class="quiet" onclick={() => (more = true)}>{t('cc_and_bcc')}</button>{/if}
    <button type="button" class="quiet" disabled={busy} onclick={keep}>{t('close_keep')}</button>
    <button type="button" class="quiet" disabled={busy} onclick={drop}>{t('delete_draft')}</button>
  </p>
  {#if quote?.text.trim()}<p class="text quoted" dir="auto">{said(quote)}</p>{/if}
</form>
