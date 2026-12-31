<script>
  // What a new device signs in with. The secret is in the answer that made it and
  // nowhere else, so Escape does not put this away: only its button does.
  import { untrack } from 'svelte';
  import { address, system, systems } from './devices.js';

  let { speech, host, device, close } = $props();
  const { t } = $derived(speech);
  let on = $state(system(navigator.userAgent));
  let copied = $state('');
  const given = $derived([['dev_address', address(host)], ['dev_user', device.user], ['dev_secret', device.secret]]);
  const steps = $derived(systems[on].map((key) => t(key, { address: `davs://${host}/` })));
  let over = false;

  const open = (node) => untrack(() => node.showModal());

  async function copy(key, words, field) {
    try {
      await navigator.clipboard.writeText(words);
      copied = key;
    } catch {
      getSelection().selectAllChildren(field); // the browser allows no copy: it is marked, to be copied by hand
    }
  }

  function done() {
    over = true;
    close();
  }
</script>

<dialog {@attach open} aria-labelledby="new-title" oncancel={(e) => e.preventDefault()} onkeydown={(e) => e.key === 'Escape' && e.preventDefault()}
  onclose={(e) => over || e.currentTarget.showModal()}>
  <h2 id="new-title">{t('dev_sign_in_on', { name: device.name })}</h2>
  <p class="hint">{t('dev_once')}</p>
  {#each given as [key, words] (key)}
    <div class="give">
      <strong id={key}>{t(key)}</strong>
      <code aria-labelledby={key}>{words}</code>
      <button type="button" class="quiet" aria-label={t('dev_copy_it', { what: t(key) })} onclick={(e) => copy(key, words, e.currentTarget.previousElementSibling)}>{t(copied === key ? 'dev_copied' : 'dev_copy')}</button>
    </div>
  {/each}
  <p class="gone" role="status">{copied ? t('dev_copied_it', { what: t(copied) }) : ''}</p>
  <label>{t('dev_how')}
    <select bind:value={on}>
      <option value="linux">{t('dev_linux')}</option>
      <option value="mac">{t('dev_mac')}</option>
      <option value="windows">{t('dev_windows')}</option>
      <option value="phone">{t('dev_phone')}</option>
    </select>
  </label>
  <ol>
    {#each steps as step (step)}<li>{step}</li>{/each}
  </ol>
  <p class="acts"><button type="button" onclick={done}>{t('dev_done')}</button></p>
</dialog>
