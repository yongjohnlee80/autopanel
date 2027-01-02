<script>
  // Whose a mailbox is: one of the users who have none, or a name where this person has
  // no list of them.
  let { speech, users, none = '', value = $bindable('') } = $props();
  const { t } = $derived(speech);
</script>

<label>{t('belongs_to')}
  {#if users}
    <select bind:value required={!none}>
      {#if none}<option value="">{none}</option>{/if}
      {#each users as u (u)}<option>{u}</option>{/each}
    </select>
  {:else}
    <input bind:value required={!none} placeholder={none} maxlength="64" autocomplete="off" autocapitalize="none" spellcheck="false">
  {/if}
</label>
