<script context="module" lang="ts">
  import { Daytona } from '@daytona/sdk';
  const daytona = new Daytona();
</script>

<script lang="ts">
  let sandboxes: string[] = [];
  $: total = sandboxes.length;
  async function load() {
    if ((await daytona.v0.list()).length > 0) sandboxes = [...sandboxes, 'loaded'];
  }
</script>

<svelte:head>
  <script type="application/ld+json">{"@context": "https://schema.org"}</script>
</svelte:head>

{#if total < 1}
  <button on:click={() => load()}>Load {total}</button>
{:else}
  <p>Don't forget: {total} sandboxes</p>
{/if}
