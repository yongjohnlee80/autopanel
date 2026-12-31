<script>
  // The files that are sent, each with how far it is and what became of it. A
  // name that is taken is asked about here, in its row: the others go on.
  import { State } from './queue.js';
  import { fileAt } from './folder.js';

  let { speech, queue, files, there } = $props();
  const { t, say, size } = $derived(speech);
  const over = (f) => [State.done, State.failed, State.stopped, State.unknown].includes(f.state);
  const left = $derived(files.filter((f) => !over(f)).length);

  // The file that has the name, looked for once when the question comes up.
  const found = {};
  const taken = (f) => (found[`${f.key} ${f.asked}`] ??= there(f.folder, f.name));

  const words = (f) => {
    if (f.state === State.done) {
      if (f.outcome.apart) return t('sent_apart', { name: f.outcome.name });
      if (f.outcome.now === 'replaced') return t('sent_replaced');
      if (f.outcome.now === 'removed') return t('sent_removed');
      if (f.outcome.name && f.outcome.name !== f.name) return t('sent_as', { name: f.outcome.name });
      return t('sent');
    }
    if (f.state === State.failed) return say(f.error);
    if (f.state === State.unknown) return t('sent_unknown');
    if (f.state === State.settling) return t('sent_settling');
    if (f.state === State.stopped) return t('sent_stopped');
    if (f.state === State.waiting) return t('sent_waiting');
    return t('sent_so_far', { sent: size(f.sent), size: size(f.size) });
  };

  // For who can't see it: which files wait for an answer, and which came to nothing.
  const news = $derived(files.map((f) => (f.state === State.asking ? t('taken', { name: f.name }) : f.state === State.failed || f.state === State.unknown ? `${f.name}: ${words(f)}` : '')).filter(Boolean).join(' '));

  // It is there from the start, since a reader is told of what changes in it and not
  // of what comes with it, and speaks a moment later: the browser's window for
  // choosing files is closing until then. How many are left is not counted down.
  let line = $state('');
  let before = 0;
  let begun = $state(0);
  $effect(() => {
    if (left > before) begun = left;
    before = left;
  });
  // The words by themselves: the files change with every bit of progress, and a
  // wait that began anew each time would not end before the sending does.
  const message = $derived([files.length ? (left ? t('sending', { n: begun || left }) : t('sending_over')) : '', news].filter(Boolean).join('. '));
  $effect(() => {
    const text = message;
    const wait = setTimeout(() => (line = text), 700);
    return () => clearTimeout(wait);
  });
</script>

<p class="gone" aria-live="polite">{line}</p>
{#if files.length}
  <section class="sending" aria-labelledby="sending-title">
    <div class="top">
      <h2 id="sending-title">{left ? t('sending', { n: left }) : t('sending_over')}</h2>
      {#if files.some(over)}<button class="quiet" onclick={() => queue.clear()}>{t('clear')}</button>{/if}
    </div>
    <ul class="rows">
      {#each files as f (f.key)}
        <li>
          <span class="name">
            {#if f.state === State.done && f.outcome.now === 'file'}<a href={fileAt(f.outcome.id)} download={f.outcome.name}><bdi>{f.outcome.name}</bdi></a>{:else}<bdi>{f.name}</bdi>{/if}
            {#if f.state === State.asking}
              <span>{t('taken', { name: f.name })}</span>
            {:else}
              <span class={f.state === State.failed || f.state === State.unknown ? 'bad' : 'hint'}>{words(f)}</span>
            {/if}
            {#if f.state === State.sending}<progress max={f.size || 1} value={f.sent} aria-label={t('progress', { name: f.name })}></progress>{/if}
          </span>
          <span class="acts">
            {#if f.state === State.asking}
              {#await taken(f) then other}
                {#if other}
                  <button class="quiet" aria-label={t('replace_it', { name: other.name })} onclick={() => queue.answer(f.of, 'replace', other.id)}>{t('replace', { size: size(other.size), date: speech.date(other.changed) })}</button>
                {/if}
              {/await}
              <button class="quiet" onclick={() => queue.answer(f.of, 'both')}>{t('both')}</button>
              <button class="quiet" onclick={() => queue.answer(f.of, 'skip')}>{t('skip')}</button>
            {:else if !over(f)}
              <button class="quiet" disabled={f.stopped} aria-label={t('stop_it', { name: f.name })} onclick={() => queue.stop(f.of)}>{t('stop')}</button>
            {:else if f.state !== State.done}
              <button class="quiet" aria-label={t('send_it_again', { name: f.name })} onclick={() => queue.again(f.of)}>{t('send_again')}</button>
            {/if}
          </span>
        </li>
      {/each}
    </ul>
  </section>
{/if}
