// Native UI entry of the answerlines test plugin. The manifest must name a
// form for the account type; the e2e suite creates its accounts through the
// API, so the form shows nothing.
export function register(host) {
  host.registerComponent('LinesForm', { render: () => null })
}
