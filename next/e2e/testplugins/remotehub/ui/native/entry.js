// Native UI entry of the remotehub test plugin. The manifest must name a
// form for the account type and the settings; the tests write both through
// the API, so they show nothing.
export function register(host) {
  host.registerComponent('RemoteHubForm', { render: () => null })
  host.registerComponent('RemoteHubSettings', { render: () => null })
}
