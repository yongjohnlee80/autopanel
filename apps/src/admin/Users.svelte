<script>
  import Facts from './Facts.svelte';
  import Pair from './Pair.svelte';

  let { speech, of } = $props();
  const { t, date } = $derived(speech);
  const last = (u) => (u.last_login_at ? date(u.last_login_at) : t('never'));
  const locked = (u) => u.locked_until * 1000 > Date.now();
  const state = (u) => (u.disabled ? t('disabled') : locked(u) ? t('locked', { time: date(u.locked_until) }) : u.must_change ? t('must_change') : '');
  const rows = $derived((of('auth.user.list').value ?? []).map((u) => ({ id: u.name, user: u, mark: u.disabled || locked(u) ? 'warn' : '', name: u.name, hint: t(`role.${u.role}`), end: state(u) })));
</script>

{#if rows.length}
  <Pair {speech} {rows} label={t('users')} choose={t('choose_user')}>
    {#snippet details({ user: u })}
      <Facts facts={[
        [t('role'), t(`role.${u.role}`)],
        [t('two_factor'), t(u.totp ? 'on' : 'off')],
        [t('last_in'), last(u)],
        [t('state'), state(u)],
      ]} />
    {/snippet}
  </Pair>
{/if}
