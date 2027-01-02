<script>
  // Facts of one thing: [[what, value], …]. One with no value is left out.
  let { facts } = $props();
</script>

<dl>
  {#each facts.filter(([, v]) => v !== undefined && v !== null && v !== '') as [k, v] (k)}<dt>{k}</dt><dd>{v}</dd>{/each}
</dl>
