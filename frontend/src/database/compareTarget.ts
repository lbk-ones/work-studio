import type { Profile, Response } from './api'

export type CompareTarget = {
  profile: Profile
  connection: Response
  catalog: string
  schema: string
  table: string
}
