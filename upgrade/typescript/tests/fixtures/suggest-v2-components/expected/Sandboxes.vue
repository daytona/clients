<template>
  <button @click="run">Run</button>
</template>

<script setup lang="ts">
import { Daytona } from '@daytona/sdk'

const d = new Daytona()
async function run() {
  // daytona-v2: d.v2.list()
  // daytona-v2:   docs: https://example.test/migrate#client-list
  await d.v0.list()
}
</script>
