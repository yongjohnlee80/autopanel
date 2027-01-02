<script>
  // A list, and beside it what is known of the chosen row. On a small screen one of
  // the two at a time. Each row is {id, mark, name, hint, end}.
  import { tick } from 'svelte';
  import { MARKS } from './look.js';

  let { speech, rows, label, choose, details, on = $bindable(null) } = $props(); // on: the chosen row's id, for the row may be another object after a reading
  const { t } = $derived(speech);
  let list = $state();
  let box = $state();
  const row = $derived(rows.find((r) => r.id === on));

  async function pick(id) {
    on = id;
    await tick();
    if (list && !list.offsetParent) box?.querySelector('button')?.focus(); // the list gave way
  }

  async function back() {
    const was = on;
    on = null;
    await tick();
    list?.querySelector(`[data-row="${CSS.escape(was)}"]`)?.focus();
  }
</script>

<div class="pair" class:reading={row}>
  <ul class="rows" aria-label={label} bind:this={list}>
    {#each rows as r (r.id)}
      <li class:on={r.id === on}>
        <button class="row" data-row={r.id} aria-current={r.id === on ? 'true' : undefined} onclick={() => pick(r.id)}>
          <span class="mk {r.mark || 'none'}" aria-hidden="true">{MARKS[r.mark ?? '']}</span>
          <span class="name">{#if r.mark === 'bad' || r.mark === 'warn'}<span class="unseen">{t('needs_look')}</span>{/if}{r.name}{#if r.hint}<span class="hint">{r.hint}</span>{/if}</span>
          <span class="end">{r.end ?? ''}</span>
        </button>
      </li>
    {/each}
  </ul>
  <section class="det" aria-label={t('details')} bind:this={box}>
    {#if row}
      <button class="quiet to-list" onclick={back}>{t('to_list')}</button>
      <h2>{row.name}</h2>
      {@render details(row)}
    {:else}
      <p class="hint">{choose}</p>
    {/if}
  </section>
</div>
