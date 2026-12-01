<template>
  <main :title="count > 1 ? 'many' : 'one'">
    <template v-if="count < 2"><span>{{ count < 2 ? '<script>' : '' }}</span></template>
    <button @click="run">Run</button>
  </main>
</template>

<script lang="ts">
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona()
</script>

<script setup lang="ts">
import { ref } from 'vue'

const count = ref(0)
async function run() {
  const sandbox = await daytona.v0.create()
  if ((await daytona.v0.list()).length > 1) count.value++
  await sandbox.delete()
}
</script>

<style scoped>
main { display: grid; }
</style>
