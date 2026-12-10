export function projectHref(organisationID: string, projectID?: string) {
  const base = '/organisations/' + encodeURIComponent(organisationID) + '/projects'
  return projectID ? base + '/' + encodeURIComponent(projectID) : base
}

export function readProjectRoute() {
  const match = /^\/organisations\/([^/]+)\/projects(?:\/([^/]+))?\/?$/.exec(window.location.pathname)
  if (!match) return null
  return { organisationID: match[1].toLowerCase(), projectID: match[2]?.toLowerCase() }
}
