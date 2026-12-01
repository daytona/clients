<script context="module" lang="ts">
  import { Daytona } from '@daytonaio/sdk';
  const daytona = new Daytona();
</script>

<script lang="ts">
  let sandboxes: string[] = [];
  $: total = sandboxes.length;
  async function load() {
    sandboxes = (await daytona.list()).map(sandbox => sandbox.id);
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
