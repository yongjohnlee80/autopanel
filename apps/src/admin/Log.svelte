<script>
  import { ending, found } from './look.js';
  import Facts from './Facts.svelte';
  import Pair from './Pair.svelte';

  let { speech, of } = $props();
  const { t, date } = $derived(speech);
  const most = 200; // rows drawn: a search narrows the 1,000 that were read
  let typed = $state('');
  let query = $state('');
  const all = $derived(of('sys.audit.list').value);
  const hits = $derived(found(all, query));
  const rows = $derived(hits.slice(0, most).map((e) => {
    const end = ending(e);
    return { id: String(e.id), entry: e, mark: end.bad ? 'bad' : '', name: e.action, hint: e.actor, end: date(e.at), said: end.said };
  }));
</script>

{#if all}
  <form class="find" role="search" onsubmit={(e) => { e.preventDefault(); query = typed; }}>
    <input bind:value={typed} type="search" aria-label={t('search_log')} placeholder={t('search_log')} oninput={() => typed || (query = '')}>
    <button class="quiet">{t('search')}</button>
  </form>
  {#if hits.length > most}<p class="hint" role="status">{t('first_of', { n: most, all: hits.length })}</p>{/if}
  {#if rows.length}
    {#key query}
      <Pair {speech} {rows} label={t('log')} choose={t('choose_entry')}>
        {#snippet details({ entry: e, said })}
          <Facts facts={[[t('at'), date(e.at)], [t('who'), e.actor], [t('subject'), e.subject], [t('how_ended'), said]]} />
        {/snippet}
      </Pair>
    {/key}
  {:else}
    <p class="empty">{t('none_found')}</p>
  {/if}
{/if}
