export interface Project {
  id: string
  organisation_id: string
  name: string
  created_at: string
  updated_at: string
}

export type ProjectTab = 'endpoints' | 'events' | 'deliveries' | 'api-keys'

export function projectHref(organisationID: string, projectID?: string) {
  const base = '/organisations/' + encodeURIComponent(organisationID) + '/projects'
  return projectID ? base + '/' + encodeURIComponent(projectID) : base
}

export function readProjectRoute() {
  const match = /^\/organisations\/([^/]+)\/projects(?:\/([^/]+))?\/?$/.exec(window.location.pathname)
  if (!match) return null
  const selected = new URLSearchParams(window.location.search).get('tab')
  const tab: ProjectTab = selected === 'events' || selected === 'deliveries' || selected === 'api-keys' ? selected : 'endpoints'
  return { organisationID: match[1].toLowerCase(), projectID: match[2]?.toLowerCase(), tab }
}
