<script>
  // One message. Its text is a stranger's and is shown as text; its own layout is
  // another document, in a frame that can run nothing, load nothing and not reach
  // this page (docs/decisions/mail.md, "The mail page's process").
  import { fileAt, htmlAt, rawAt } from './box.js';

  let { speech, message: m, failed, folders, folder, nameOf, again, onback, answer, forward, goOn, move, remove, unread, flag } = $props();
  const { t, say, size, date } = $derived(speech);

  const ready = $derived(m.files !== undefined); // the list's row is shown until all of it is here
  let asSent = $state(null); // null until a person chose
  const layout = $derived(ready && m.html && (asSent ?? !m.text.trim()));
  const many = $derived(ready && m.to.length + m.cc.length > 1);
  const trashed = $derived(ready && folders.some((f) => f.role === 'trash' && m.folders.includes(f.id)));
  const places = $derived(ready ? folders.filter((f) => !m.folders.includes(f.id) && !['drafts', 'sent'].includes(f.role)) : []);

  function chosen(e) {
    const to = folders.find((f) => f.id === e.currentTarget.value);
    e.currentTarget.value = '';
    if (to) move(m, to);
  }
</script>

{#snippet who(key, list)}
  {#if list?.length}
    <dt>{t(key)}</dt>
    <dd>{#each list as p, i (i)}{i ? ', ' : ''}{#if p.name}<bdi>{p.name}</bdi> {'<'}<bdi>{p.address}</bdi>{'>'}{:else}<bdi>{p.address}</bdi>{/if}{/each}</dd>
  {/if}
{/snippet}

<p class="back"><button class="quiet" onclick={onback}>{t('to_list')}</button></p>
<h1><bdi>{m.bare ? t('bare') : m.subject || (m.subject === undefined ? t('opening') : t('no_subject'))}</bdi></h1>
{#if failed}
  <p class="bad" role="alert">{say(failed)}</p>
  <p class="acts">
    {#if failed.name === 'mail.unreadable'}<a href={rawAt(m.id)} download>{t('download_message')}</a>
    {:else if failed.name !== 'mail.no_message'}<button onclick={again}>{t('again')}</button>{/if}
  </p>
{:else if !ready}
  <p class="hint" aria-live="polite">{t('reading')}</p>
{:else}
  <dl class="from">
    {@render who('from', m.from)}{@render who('to', m.to)}{@render who('cc', m.cc)}{@render who('bcc', m.bcc)}
    <dt>{t('date')}</dt><dd>{date(m.received)}</dd>
  </dl>
  <p class="acts">
    {#if m.draft}
      <button onclick={() => goOn(m)}>{t('go_on')}</button>
    {:else}
      <button onclick={() => answer(m, false)}>{t('reply')}</button>
      {#if many}<button class="quiet" onclick={() => answer(m, true)}>{t('reply_all')}</button>{/if}
      <button class="quiet" onclick={() => forward(m)}>{t('forward')}</button>
      <button class="quiet" onclick={() => unread(m)}>{t('mark_unread')}</button>
    {/if}
    <button class="quiet" aria-pressed={m.flagged} onclick={() => flag(m)}>{t('flag')}</button>
    {#if places.length && !m.draft}
      <select aria-label={t('move_to')} onchange={chosen}>
        <option value="">{t('move_to')}</option>
        {#each places as f (f.id)}<option value={f.id}>{nameOf(f)}</option>{/each}
      </select>
    {/if}
    <button class="quiet" onclick={() => remove(m)}>{t(trashed ? 'delete_for_good' : 'delete')}</button>
  </p>
  {#if m.draft && m.html}<p class="hint">{t('layout_lost')}</p>{/if}
  {#if m.html && m.text.trim()}
    <p class="acts"><button class="quiet" aria-pressed={layout} onclick={() => (asSent = !layout)}>{t('as_sent')}</button></p>
  {/if}
  {#if layout}
    <p class="hint">{t('as_sent_hint')}</p>
    <iframe title={t('message')} src={htmlAt(m.id)} sandbox="allow-popups allow-popups-to-escape-sandbox" referrerpolicy="no-referrer"></iframe>
  {:else if m.text.trim()}
    <p class="text" dir="auto">{m.text}</p>
  {:else}
    <p class="hint">{t('no_text')}</p>
  {/if}
  {#if m.cut && !layout}<p class="hint">{t('cut')} <a href={rawAt(m.id)} download>{t('download_message')}</a></p>{/if}
  {#if m.files.length}
    <h2>{t('files')}</h2>
    <ul class="files">
      {#each m.files as f, i (i)}
        <li><a href={fileAt(m.id, i)} download><bdi>{f.name || t('unnamed')}</bdi></a> <span class="hint">{size(f.size)}</span></li>
      {/each}
    </ul>
    {#if m.more_files}<p class="hint">{t('more_files')} <a href={rawAt(m.id)} download>{t('download_message')}</a></p>{/if}
  {/if}
{/if}
