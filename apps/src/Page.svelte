<script>
  // One person's page. What it asks goes by a session of its own, which is theirs
  // and nobody's after them: App makes this anew for another person.
  import { untrack } from 'svelte';
  import NewPassphrase from './NewPassphrase.svelte';
  import Home from './Home.svelte';
  import Drive from './drive/Drive.svelte';
  import Mail from './mail/Mail.svelte';

  let { session: everyones, speech, router, path, user, app, over, unsaved, signOut, changed } = $props();
  const { t } = $derived(speech);
  const session = untrack(() => everyones.mine());
</script>

<div class="page" hidden={over} inert={over}>
  {#if user.must_change}
    <NewPassphrase {session} {speech} {user} done={changed} {signOut} />
  {:else}
    <Home {user} {speech} {router} {path} {signOut} {app} />
    {#if unsaved}<p class="note"><span class="bad" role="alert">{t('out_unsaved')}</span></p>{/if}
    {#if app === 'mail'}<Mail {session} {speech} {router} {path} />{/if}
    {#if app === 'drive'}<Drive {session} {speech} {router} {path} />{/if}
  {/if}
</div>
