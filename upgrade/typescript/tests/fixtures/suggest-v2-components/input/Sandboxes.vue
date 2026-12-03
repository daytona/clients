<template>
  <button @click="run">Run</button>
</template>

<script setup lang="ts">
import { Daytona } from '@daytona/sdk'

const d = new Daytona()
async function run() {
  await d.v0.list()
}
</script>
