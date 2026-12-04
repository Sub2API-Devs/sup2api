// The consent page of an install not registered yet (from the market or an
// uploaded file): nothing is installed before the consent (CONTRACTS §5.7).
export default {
  uploadMissing: 'The plugin package is no longer on this page (it was reloaded, for example). Go back to the plugin list and choose the file again.',
  backToList: 'Back to plugins',
  packageChanged: 'The plugin package has changed. Please review it again.',
  steps: {
    install: { consent: 'Approve permissions', install: 'Install', start: 'Enable', note: 'Nothing is installed yet. The plugin is installed and enabled only once you approve; cancelling leaves nothing behind.' },
    upgrade: { consent: 'Approve permissions', install: 'Install new version', start: 'Upgrade node by node', note: 'Nothing has changed yet: the running v{from} keeps serving. v{version} is installed and the upgrade starts only once you approve; cancelling leaves nothing behind.' }
  },
  newRisk: '{n} new or widened high-risk permission | {n} new or widened high-risk permissions',
  newRiskTitle: 'New or widened high-risk permissions',
  newRiskHint: 'This version newly asks for, or widens the scope of, the high or critical host permissions below; acknowledge them before approving.',
  ack: 'I understand the new high-risk permissions',
  ackRequired: 'Acknowledge the new high-risk permissions first.',
  egress: 'Egress domains',
  egressHint: 'The domains the plugin may reach through the core (the scope of the net host permission).',
  egressNewMark: ' (new)',
  approvedNote: 'This version was approved before and is not approved again; continuing starts its enable or upgrade directly.',
  cancelInstall: 'Cancel install',
  cancelUpgrade: 'Cancel upgrade',
  converters: {
    title: 'Converters',
    count: 'This plugin provides {n} protocol converter. | This plugin provides {n} protocol converters.',
    builtin: 'built-in',
    duplicateInbound: 'The inbound side of {protocol} already has a converter ({current})',
    keep: 'Keep the current one ({current}) — the plugin\'s converter is not in effect once installed',
    replace: 'Replace it with the plugin\'s',
    replaceImpact: 'Affects {endpoints} endpoints and {accounts} accounts',
    builtinNote: 'Replacing a built-in converter is confirmed once more when you approve',
    duplicateOutbound: 'The outbound side of {protocol} already has a converter ({current}). Only the owner provides the outbound side; the plugin\'s is not in effect.',
    own: '{protocol} {side} — the plugin\'s own protocol, in effect once installed',
    inUse: '{protocol} {side} — the plugin\'s converter is already in use',
    later: 'You can switch at any time on the “Protocols and conversion” page after installing.',
    side: { inbound: 'inbound side', outbound: 'outbound side' },
    sideShort: { inbound: 'inbound', outbound: 'outbound' },
    confirmTitle: 'Replace built-in converters',
    confirmBody: 'The plugin\'s converters will replace these built-in ones:',
    confirmItem: '{protocol}: {endpoints} endpoints, {accounts} accounts',
    confirmEndpoints: 'Endpoints: {list}',
    confirmAccountType: '{label}: {accounts} accounts',
    confirmOk: 'Replace and install',
    resultInactive: '{n} converters are not in effect; switch on the “Protocols and conversion” page',
    resultUnconfirmed: 'The built-in converter was not replaced: not confirmed'
  },
  answer: {
    title: 'This plugin writes the answers',
    plugin: 'Writes the answers clients receive and decides the usage billed',
    pluginHint: 'For requests through these accounts the plugin hands back both the answer and its usage data; the core bills by what the plugin hands back and no longer reads the upstream\'s answer itself.',
    converter: 'Converts and writes the answers clients receive',
    converterHint: 'A converter does not affect billing.',
    accountTypes: 'Account types: {list}',
    protocols: 'Protocols it converts: {list}',
    ack: 'I understand this plugin is responsible for answers and usage data',
    ackRequired: 'Acknowledge first that this plugin is responsible for answers and usage data.'
  }
}
