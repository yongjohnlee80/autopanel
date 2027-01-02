<script>
  import { routeRows } from './look.js';
  import Facts from './Facts.svelte';
  import Pair from './Pair.svelte';

  let { speech, of } = $props();
  const { t, date } = $derived(speech);
  const until = (c) => (!c ? '' : c.state === 'none' ? t('cert_none') : c.state === 'unknown' ? t('cert_unknown') : t(c.state === 'expired' ? 'cert_expired' : 'cert_until', { time: date(c.not_after) }));
  const rows = $derived(routeRows(of('gate.route.list').value, of('certs.list').value).map((r) => ({ ...r, hint: r.upstream ? t('leads_to', { to: r.upstream }) : t('own_name'), end: until(r.cert) })));
</script>

{#if rows.length}
  <Pair {speech} {rows} label={t('routes')} choose={t('choose_route')}>
    {#snippet details(r)}
      <Facts facts={[
        [t('to'), r.upstream || t('own_name')],
        [t('certificate'), until(r.cert)],
        [t('issuer'), r.cert?.issuer],
        [t('renews_from'), r.cert?.renew_from ? date(r.cert.renew_from) : ''],
        [t('last_order'), r.cert?.failed_at ? t('failed_at', { time: date(r.cert.failed_at) }) : ''],
        [t('why'), r.cert?.error],
      ]} />
    {/snippet}
  </Pair>
{:else if of('gate.route.list').value}
  <p class="empty">{t('no_routes')}</p>
{/if}
