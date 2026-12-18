/*
 * ci-job — a sandbox that deletes itself when its job's process exits.
 *
 * Starts a job in a sandbox, arms a `delete` process exit action on the job's
 * process, and lets the job finish: the sandbox is deleted with no idle
 * timeout and no credential inside it. The orchestrator (this script) could
 * exit right after arming; it waits only to show the sandbox going away.
 *
 * Opt-in (`run-examples.sh` runs it with `DAYTONA_RUN_PROCESS_EXIT=1`): the
 * sandbox's region must offer process exit actions.
 *
 * Run (from examples):
 *     DAYTONA_API_KEY=dtn_... \
 *       npx tsx typescript/ci-job/index.ts
 */

import { NotFoundError } from '@daytona/sdk/v2'
import { assertStarted, client, section, info, pass, fail, RUN, sandboxImage } from '../_common'

const JOB = "echo 'running the tests'; sleep 15; echo 'tests passed'"
const DELETE_WAIT_SECONDS = 180

async function main(): Promise<number> {
  const daytona = client()

  section('create')
  const sandbox = await daytona.create(await sandboxImage(daytona), { name: `ci-job-${RUN}`, waitSeconds: 200 })
  info(`created id=${sandbox.id} state=${sandbox.state}`)

  let armed = false
  try {
    assertStarted(sandbox)

    section('start the job and arm delete on its exit')
    const job = await sandbox.process.start(JOB)
    const { pid } = await job.get()
    if (pid === undefined) {
      fail("the job's process reported no pid")
      return 1
    }
    const action = await sandbox.createProcessExitAction({ pid, action: 'delete' })
    armed = true
    info(`action ${action.id} is ${action.status}: delete when pid ${pid} exits`)

    section('the job ends; the sandbox is deleted')
    try {
      await sandbox.wait({ until: 'destroyed', timeoutSeconds: DELETE_WAIT_SECONDS })
    } catch (error) {
      if (!(error instanceof NotFoundError)) throw error // NotFoundError: already purged, so deleted.
    }
    pass(`sandbox ${sandbox.id} was deleted when its job exited`)
    return 0
  } finally {
    if (sandbox.state !== 'destroyed') {
      // The action did not fire (or was never armed): clean up by hand.
      if (armed) info('the sandbox was not deleted by its action; deleting it')
      await daytona.delete(sandbox).catch((error: unknown) => {
        if (!(error instanceof NotFoundError)) throw error
      })
    }
  }
}

main().then(
  (code) => process.exit(code),
  (e) => {
    console.error('Error:', e)
    process.exit(1)
  },
)
