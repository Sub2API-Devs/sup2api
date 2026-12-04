// The consent page of an install not registered yet (from the market or an
// uploaded file): nothing is installed before the consent (CONTRACTS §5.7).
export default {
  uploadMissing: '插件包文件已不在页面上（例如刷新了页面），请回到插件列表重新选择文件。',
  backToList: '回插件列表',
  packageChanged: '插件包已变化，请重新审查。',
  steps: {
    install: { consent: '确认授权', install: '安装', start: '启用', note: '现在什么都还没安装。同意授权后才安装并启用；取消则不留下任何记录。' },
    upgrade: { consent: '确认授权', install: '安装新版本', start: '逐节点升级', note: '现在什么都还没改：当前运行的 v{from} 照常服务。同意授权后才安装 v{version} 并开始升级；取消则不留下任何记录。' }
  },
  newRisk: '新增或扩大 {n} 项高风险权限',
  newRiskTitle: '新增或扩大的高风险权限',
  newRiskHint: '这个版本新申请或扩大了下列高风险或极高风险的宿主权限（例如联网多了新域名），确认了解后才能同意授权。',
  ack: '我已了解新增的高风险权限',
  ackRequired: '请先确认已了解新增的高风险权限。',
  egress: '出口域名',
  egressHint: '插件经核心对外连接时可访问的域名（宿主权限 net 的范围）。',
  egressNewMark: '（新增）',
  approvedNote: '这个版本此前已经授权过，不会重新授权；继续后直接开始启用或升级。',
  cancelInstall: '取消安装',
  cancelUpgrade: '取消升级',
  converters: {
    title: '转换器',
    count: '这个插件提供 {n} 个协议转换器。',
    builtin: '内置',
    duplicateInbound: '{protocol} 入站侧已经有转换器（{current}）',
    keep: '保留现有（{current}）— 新插件的转换器安装后不生效',
    replace: '替换为新插件的',
    replaceImpact: '受影响：{endpoints} 个端点、{accounts} 个账号',
    builtinNote: '替换内置转换器，批准时需要再确认一次',
    duplicateOutbound: '{protocol} 出站侧已经有转换器（{current}）。出站侧只由所有者提供，这个插件的不会生效。',
    own: '{protocol} {side} — 这个插件自己的协议，安装后生效',
    inUse: '{protocol} {side} — 已在使用这个插件的转换器',
    later: '安装后可以在“协议与转换”页随时切换。',
    side: { inbound: '入站侧', outbound: '出站侧' },
    sideShort: { inbound: '入站', outbound: '出站' },
    confirmTitle: '替换内置转换器',
    confirmBody: '以下内置转换器将被这个插件的替换：',
    confirmItem: '{protocol}：{endpoints} 个端点、{accounts} 个账号',
    confirmEndpoints: '端点：{list}',
    confirmAccountType: '{label}：{accounts} 个账号',
    confirmOk: '替换并安装',
    resultInactive: '{n} 项转换器未生效，可在“协议与转换”页切换',
    resultUnconfirmed: '内置转换器未替换：没有确认'
  },
  answer: {
    title: '这个插件负责生成回答',
    plugin: '生成给客户端的回答，并决定计费用量',
    pluginHint: '经这些账号的请求，回答内容和用量数据都由插件交回，核心按插件交回的数据计费，不再直接读取上游的回答。',
    converter: '转换并生成给客户端的回答',
    converterHint: '转换器不影响计费。',
    accountTypes: '账号类型：{list}',
    protocols: '提供转换器的协议：{list}',
    ack: '我了解这个插件负责回答内容和用量数据',
    ackRequired: '请先确认已了解这个插件负责回答内容和用量数据。'
  }
}
