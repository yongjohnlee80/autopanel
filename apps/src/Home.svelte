<script>
  // What a signed-in person sees until an application stands here. Mail and
  // the drive each add a page of their own (docs/decisions/site.md).
  let { user, signOut } = $props();
</script>

<header>
  <strong>AutoPanel</strong>
  <span class="who">{user.name}</span>
  <button class="quiet" onclick={signOut}>Sign out</button>
</header>
<main class="card">
  <h1>You are signed in</h1>
  <p>There is no application here yet.</p>
</main>
