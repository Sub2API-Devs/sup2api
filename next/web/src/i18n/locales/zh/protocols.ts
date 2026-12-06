// 协议与转换页（设计 #25 §UB.2）。
export default {
  title: '协议与转换',
  description: '每个协议由谁转换、哪些账号开放了它',
  views: { label: '视图', list: '协议列表', matrix: '转换矩阵' },
  filters: { search: '搜索协议', platform: '平台', allPlatforms: '全部平台', domain: '类型', allDomains: '全部类型', attention: '只看需要处理的' },
  domains: { chat: '对话', images: '生图', embeddings: '嵌入', count_tokens: '计数', other: '其他' },
  columns: { protocol: '协议', owner: '所有者', inbound: '入站转换器', outbound: '出站转换器', accounts: '开放的账号' },
  owner: { core: '核心', none: '无（没有运行中的插件声明它）', label: '所有者：', domain: '领域：{domain}' },
  provider: { builtin: '内置', ownerMark: '所有者' },
  state: { owner: '生效中', replaced: '已替换', activeReplaced: '生效中 · 已替换', inactive: '未生效', none: '无转换器', activatable: '无转换器 · 可启用', notProvided: '未提供转换器' },
  inactiveCount: '+{n} 个未生效',
  outboundInactive: '+{n} 个未生效（出站侧不可替换）',
  outboundFixed: '出站侧只由所有者提供，不能替换',
  accounts: { extra: '勾选 {n}', modelRule: '规则 {n}', stale: '{n} 个失效', open: '查看开放 {protocol} 的账号' },
  health: { failures: '近 1 小时失败 {n} 次', latency: 'p99 {ms} ms' },
  warnings: {
    no_inbound_converter: '这个协议当前没有生效的入站转换器',
    owner_gone: '协议的所有者没有提供转换器，可以切换到候选的提供者',
    converter_unhealthy: '生效的插件转换器持续失败',
    stale_accounts: '有账号勾选了这个协议，但当前没有可用的转换器'
  },
  reverted: { banner: '{n} 个协议的入站转换器已自动回退到所有者', view: '查看' },
  drawer: {
    tabs: { converters: '转换器', accounts: '账号', events: '记录' },
    inbound: '入站侧',
    inboundHint: '把这个协议的客户端请求读进来，把回答写回去',
    outbound: '出站侧',
    outboundHint: '把请求发给声明这个协议的账号，读它的回答',
    chosenBy: '由 {user} 于 {time} 启用',
    switch: '切换为选中的提供者',
    noConverter: '没有转换器',
    notFound: '没有这个协议，它可能已随插件卸载'
  },
  switch: {
    confirm: '把 {protocol} 的入站转换器从 {from} 切换为 {to}？切换后立即对全集群的新请求生效，并记入审计。',
    confirmFirst: '由 {to} 提供 {protocol} 的入站转换器？启用后立即对全集群的新请求生效，并记入审计。',
    restore: '恢复由 {owner} 提供 {protocol} 的入站转换器？',
    builtinTitle: '替换内置转换器',
    builtinBody: '这个插件将读取并改写经转换的 {protocol} 请求与回答。\n受影响的端点：{endpoints}\n受影响的账号类型：{types}（共 {n} 个账号）',
    builtinConfirm: '替换内置转换器',
    none: '无',
    done: '已切换',
    stale: '数据已变化，请重新确认'
  },
  reasons: {
    owner_kept: '安装时选择了保留现有转换器',
    owner_gone: '所有者没有提供转换器，可以手动启用',
    not_chosen: '管理员选择了另一个提供者',
    chosen_not_enabled: '已被选中，插件启用后生效；在此之前由所有者提供',
    duplicate: '这个插件重复提供了同一侧的转换器，都不生效',
    plugin_disabled: '插件已停用',
    outbound_not_replaceable: '出站侧只由所有者提供，不能替换',
    ir_version_mismatch: '转换器的 IR 版本与核心不兼容'
  },
  events: {
    time: '时间',
    action: '动作',
    change: '变更',
    actor: '操作人',
    choose: '选择',
    switch: '切换',
    revert: '自动回退',
    system: '系统',
    none: '无',
    empty: '还没有切换过',
    reasons: { plugin_uninstalled: '插件已卸载', plugin_disabled: '插件已停用', no_longer_declared: '在用的版本不再声明这个转换器' }
  },
  accountsTab: {
    account: '账号',
    type: '账号类型',
    source: '来源',
    sources: { extra: '账号勾选', model_rule: '模型规则', declared: '类型声明' },
    models: '{n} 个模型',
    stale: '失效',
    staleOnly: '只看失效的',
    empty: '没有账号开放这个协议'
  },
  matrix: { client: '客户端协议', upstream: '账号声明协议', sides: '入站 {inbound} · 出站 {outbound}', empty: '没有可用的转换' },
  empty: { none: '没有协议', filtered: '没有符合条件的协议' }
}
