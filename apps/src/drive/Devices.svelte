<script>
  // A member's devices: each a computer or a phone that opens their drive in its
  // own file app, with a secret of its own. The list is the core's, asked for again
  // after every change.
  import { onMount } from 'svelte';
  import { about, address } from './devices.js';
  import AddDevice from './AddDevice.svelte';
  import NewDevice from './NewDevice.svelte';
  import RemoveDevice from './RemoveDevice.svelte';

  // host is where they open it: '' when there is no such host, null while it isn't known.
  let { session, speech, call, host } = $props();
  const { t, say } = $derived(speech);
  let devices = $state.raw(null);
  let ask = $state.raw(null); // {act: 'add' | 'new' | 'remove', device, host}
  let failed = $state('');
  let told = $state('');
  let news = $state(''); // what to tell once the dialog has gone: a reader is told of nothing behind one
  let turn = 0;

  async function read() {
    const mine = ++turn;
    try {
      const got = await call('drive.device.list', {});
      if (mine !== turn) return;
      devices = got;
      failed = '';
    } catch (e) {
      if (mine === turn) failed = say(e);
    }
  }

  onMount(() => {
    read();
    return session.onBack(read);
  });

  // A moment after the dialog has gone, for the page is there again for a reader only then.
  $effect(() => {
    if (ask || !news) return;
    const words = news;
    const wait = setTimeout(() => {
      told = words;
      news = '';
    }, 200);
    return () => clearTimeout(wait);
  });

  const close = () => (ask = null);

  // What a question asks for. A refusal is thrown to it. The list is read again
  // either way: an answer that was lost may have been a yes.
  async function change(verb, param) {
    told = news = '';
    try {
      return await call(verb, param);
    } finally {
      read();
    }
  }

  // Its answer takes any question's place, however late it comes: the secret in it has to be seen.
  async function add(param) {
    const at = host;
    ask = { act: 'new', device: await change('drive.device.add', param), host: at };
  }

  async function remove(device) {
    const asked = ask;
    await change('drive.device.revoke', { id: device.id });
    if (ask === asked) ask = null; // a late answer closes no other question
    news = t('dev_removed', { name: device.name });
  }
</script>

<div class="top">
  <h1>{t('devices')}</h1>
  {#if host}<span class="acts"><button onclick={() => (ask = { act: 'add' })}>{t('dev_add')}</button></span>{/if}
</div>
<p class="hint">{host === '' ? t('dev_no_host') : host ? t('dev_what_at', { address: address(host) }) : t('dev_what')}</p>
<p role="status">{told}</p>
{#if failed}
  <p class="bad" role="alert">{failed}</p>
  <p><button onclick={read}>{t('again')}</button></p>
{/if}
{#if devices?.length}
  <ul class="rows">
    {#each devices as d (d.id)}
      <li>
        <span class="name"><bdi>{d.name}</bdi><span class="hint">{about(d, speech)}</span></span>
        <span class="acts"><button class="quiet" aria-label={t('dev_remove_it', { name: d.name })} onclick={() => (ask = { act: 'remove', device: d })}>{t('remove')}</button></span>
      </li>
    {/each}
  </ul>
{:else if devices}
  <p class="hint">{t('dev_none')}</p>
{:else if !failed}
  <p class="hint" aria-live="polite">{t('reading')}</p>
{/if}

{#if ask?.act === 'add'}
  <AddDevice {session} {speech} {call} done={add} {close} />
{:else if ask?.act === 'new'}
  <NewDevice {speech} host={ask.host} device={ask.device} {close} />
{:else if ask?.act === 'remove'}
  <RemoveDevice {session} {speech} device={ask.device} done={remove} {close} />
{/if}
