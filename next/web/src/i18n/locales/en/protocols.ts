// The protocols and conversion page (design #25 §UB.2).
export default {
  title: 'Protocols & conversion',
  description: 'Who converts each protocol, and which accounts open it',
  views: { label: 'View', list: 'Protocols', matrix: 'Conversion matrix' },
  filters: { search: 'Search protocols', platform: 'Platform', allPlatforms: 'All platforms', domain: 'Kind', allDomains: 'All kinds', attention: 'Needs attention only' },
  domains: { chat: 'Chat', images: 'Images', embeddings: 'Embeddings', count_tokens: 'Token counting', other: 'Other' },
  columns: { protocol: 'Protocol', owner: 'Owner', inbound: 'Inbound converter', outbound: 'Outbound converter', accounts: 'Accounts opening it' },
  owner: { core: 'Core', none: 'None (no running plugin declares it)', label: 'Owner:', domain: 'Domain: {domain}' },
  provider: { builtin: 'Built-in', ownerMark: 'owner' },
  state: { owner: 'In effect', replaced: 'Replaced', activeReplaced: 'In effect · replaced', inactive: 'Not in effect', none: 'No converter', activatable: 'No converter · can be enabled', notProvided: 'Provides no converter' },
  inactiveCount: '+{n} not in effect',
  outboundInactive: '+{n} not in effect (the outbound side cannot be replaced)',
  outboundFixed: 'The outbound side is provided by the owner only and cannot be replaced',
  accounts: { extra: '{n} ticked', modelRule: '{n} by rule', stale: '{n} stale', open: 'Show the accounts opening {protocol}' },
  health: { failures: '{n} failures in the last hour', latency: 'p99 {ms} ms' },
  warnings: {
    no_inbound_converter: 'No inbound converter of this protocol is in effect now',
    owner_gone: 'The owner of the protocol provides no converter; a candidate can be switched to',
    converter_unhealthy: 'The plugin converter in effect keeps failing',
    stale_accounts: 'Some accounts have this protocol ticked while no conversion serves it'
  },
  reverted: { banner: 'The inbound converter of {n} protocol(s) was reverted to the owner automatically', view: 'View' },
  drawer: {
    tabs: { converters: 'Converters', accounts: 'Accounts', events: 'History' },
    inbound: 'Inbound side',
    inboundHint: 'Reads the client requests of this protocol and writes the answers back',
    outbound: 'Outbound side',
    outboundHint: 'Sends requests to the accounts declaring this protocol and reads their answers',
    chosenBy: 'Enabled by {user} at {time}',
    switch: 'Switch to the selected provider',
    noConverter: 'No converter',
    notFound: 'No such protocol; it may have gone with its plugin'
  },
  switch: {
    confirm: 'Switch the inbound converter of {protocol} from {from} to {to}? It takes effect for new requests on every node at once and is audited.',
    confirmFirst: 'Let {to} provide the inbound converter of {protocol}? It takes effect for new requests on every node at once and is audited.',
    restore: 'Let {owner} provide the inbound converter of {protocol} again?',
    builtinTitle: 'Replace the built-in converter',
    builtinBody: 'This plugin will read and rewrite the converted {protocol} requests and answers.\nEndpoints affected: {endpoints}\nAccount types affected: {types} ({n} accounts in all)',
    builtinConfirm: 'Replace the built-in converter',
    none: 'none',
    done: 'Switched',
    stale: 'The data has changed; please confirm again'
  },
  reasons: {
    owner_kept: 'The existing converter was kept at install',
    owner_gone: 'The owner provides no converter; it can be enabled by hand',
    not_chosen: 'An administrator chose another provider',
    chosen_not_enabled: 'Chosen; in force once the plugin is enabled. The owner provides meanwhile',
    duplicate: 'The plugin gives the converter of this side twice; neither counts',
    plugin_disabled: 'The plugin is disabled',
    outbound_not_replaceable: 'The outbound side is provided by the owner only and cannot be replaced',
    ir_version_mismatch: "The converter's IR version is not compatible with the core"
  },
  events: {
    time: 'Time',
    action: 'Action',
    change: 'Change',
    actor: 'By',
    choose: 'Chosen',
    switch: 'Switched',
    revert: 'Reverted automatically',
    system: 'System',
    none: 'none',
    empty: 'Never switched',
    reasons: { plugin_uninstalled: 'the plugin was uninstalled', plugin_disabled: 'the plugin was disabled', no_longer_declared: 'the version in use no longer declares the converter' }
  },
  accountsTab: {
    account: 'Account',
    type: 'Account type',
    source: 'Source',
    sources: { extra: 'Ticked on the account', model_rule: 'Model rule', declared: 'Declared by the type' },
    models: '{n} model(s)',
    stale: 'Stale',
    staleOnly: 'Stale only',
    empty: 'No account opens this protocol'
  },
  matrix: { client: 'Client protocol', upstream: 'Protocol the accounts declare', sides: 'Inbound {inbound} · outbound {outbound}', empty: 'No conversion is available' },
  empty: { none: 'No protocols', filtered: 'No protocol matches' }
}
