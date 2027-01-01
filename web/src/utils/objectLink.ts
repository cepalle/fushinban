// SPDX-License-Identifier: AGPL-3.0-or-later

/** Address of the page of a host, or of a service when `serviceDesc` is given. */
export function objectPath(hostName: string, serviceDesc?: string): string {
  const host = encodeURIComponent(hostName);
  return serviceDesc ? `/services/${host}/${encodeURIComponent(serviceDesc)}` : `/hosts/${host}`;
}

/** Name of a host, or of a service when `serviceDesc` is given, as the lists show it. */
export function objectLabel(hostName: string, serviceDesc?: string): string {
  return serviceDesc ? `${hostName} / ${serviceDesc}` : hostName;
}

/**
 * Address of the page of a node of the impact graph, named `host` or `host/service`. A host name
 * holds no slash; a service description may.
 */
export function graphNodePath(node: string): string {
  const slash = node.indexOf('/');
  return slash < 0 ? objectPath(node) : objectPath(node.slice(0, slash), node.slice(slash + 1));
}

/** State to attach to a link leaving a filtered list, so that the page can come back to it. */
export function listLinkState(search: string): { readonly listSearch: string } {
  return { listSearch: search };
}

/** Address of the list a detail page was opened from, with its filters when they are known. */
export function listReturnPath(listPath: string, state: unknown): string {
  if (typeof state !== 'object' || state === null) return listPath;
  const search: unknown = Reflect.get(state, 'listSearch');
  return typeof search === 'string' && search.startsWith('?') ? listPath + search : listPath;
}
