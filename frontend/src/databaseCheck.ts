import type { Pipeline } from './studio'
import type { StepDraft } from './pipelineSteps'

export const databaseCheckID = 'database-check'

/** A copied pipeline can reference an environment, but never copies its grant. */
export function databaseCheckProject(pipeline: Pick<Pipeline, 'stages'>) {
  const projects = new Set<string>()
  for (const stage of pipeline.stages || []) {
    for (const main of stage.steps || []) {
      for (const step of [main, main.post]) {
        if (step?.component === databaseCheckID) projects.add(step.settings?.projectId || '')
      }
    }
  }
  return projects.size === 1 ? [...projects][0] : ''
}

export function prepareDatabaseCheck(step: StepDraft, projectId = '') {
  step.component = databaseCheckID
  step.settings = { projectId, environmentId: '', table: '', columns: '' }
  step.argsText = step.command = step.pattern = step.credentialId = step.selectedTool = step.toolVersion = step.workDir = ''
  step.local = false
  if (step.timeout < 1 || step.timeout > 120) step.timeout = 30
}
