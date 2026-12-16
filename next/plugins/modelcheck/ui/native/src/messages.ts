// Modelcheck UI messages, registered under plugin.modelcheck.* via host.addMessages.
// vue-i18n syntax: avoid the special characters @ | { } in plain text.
// Wording stays neutral: "model verification", "fingerprint matched / mismatched".
const zh = {
  title: '模型检测',
  subtitle: '仅对原生暴露 OpenAI / Anthropic / Gemini 对话协议的账号生效（不用转换协议检测），由可插拔验证组件核对模型指纹，并在账号页标记结果。',
  refresh: '刷新',
  actionFailed: '操作失败',
  cancel: '取消',
  save: '保存',
  discard: '放弃修改',
  edit: '编辑',
  remove: '删除',
  sep: '、',
  // ModelCheckAccountTab: the core reads the detail tab label at plugin.modelcheck.tabs.<component>.
  tabs: { status: '检测结果', config: '检测配置', ModelCheckAccountTab: '模型检测' },
  state: { matched: '指纹相符', mismatched: '指纹不符', low_confidence: '置信度不足', insufficient: '样本不足', pending: '待检测', running: '检测中', error: '失败' },
  votes: {
    matched: '相符 {m}/{n}',
    mismatched: '不符 {m}/{n}',
    all: '相符 {m} · 不符 {x} · 置信度不足 {l}（共 {n} 轮）'
  },
  badge: {
    matched: '✓ 指纹 {m}/{t}',
    mismatched: '✗ 指纹 {m}/{t}',
    unknown: '? 指纹 {m}/{t}',
    running: '检测中 {m}/{t}'
  },
  run: {
    now: '立即检测',
    retest: '重测',
    filtered: '立即检测筛选结果',
    filteredConfirm: '对筛选到的 {n} 项（账号 × 模型）立即检测？检测在后台排队执行，会消耗这些账号的额度。',
    noAccounts: '没有账号符合搜索条件',
    queued: '已加入检测队列：{n} 项'
  },
  source: { account: '单账号配置', group: '分组 {name}' },
  stats: { total: '纳管总数', matched: '指纹相符', mismatched: '指纹不符', low_confidence: '置信度不足', insufficient: '样本不足', pending: '待检测' },
  filter: {
    all: '全部',
    group: '分组',
    account: '账号',
    accountPlaceholder: '账号名称或 ID',
    accountChip: '账号：{name}',
    model: '声明模型',
    state: '状态',
    search: '查询',
    clear: '清除'
  },
  status: {
    loadFailed: '加载检测结果失败',
    empty: '没有符合条件的检测结果',
    col: {
      account: '账号',
      protocol: '原生协议',
      source: '规则来源',
      model: '声明模型',
      state: '结果',
      top: '比例最高模型与概率',
      checked: '最近检测'
    },
    top3: 'Top-3：{list}',
    noConfidence: '置信度不可用 · 基于 {n}/{total} 条有效样本',
    meanHint: '各校准轮概率的平均，仅供参考；结论按各轮计票（每轮第一名置信度不低于 75% 才判定）',
    reference: '参考库 {v}',
    running: '检测进行中…',
    notRun: '尚未执行首次检测',
    never: '从未'
  },
  models: { none: '没有可检测的模型，可手动输入模型 ID', placeholder: '手动补充模型 ID，多个用逗号分隔', add: '添加' },
  mode: { follow: '跟随所属分组规则', custom: '自定义检测模型', exempt: '豁免（不检测）' },
  cfg: {
    loadFailed: '加载检测配置失败',
    readonly: '你没有管理模型检测的权限，只能查看配置。',
    saved: '检测配置已保存',
    unsaved: '验证组件与默认策略有未保存的修改',
    strategy: {
      title: '验证组件与默认策略',
      hint: '仅检测原生声明并暴露对话协议的账号；挑战题经核心以账号自己的转发链路发出，凭证不出本机。',
      enabled: '启用模型检测',
      enabledHint: '关闭后不再定时检测，也不再自动停用账号；已有结果保留。',
      verifier: '默认验证组件',
      verifierHint: '在本地计算候选模型的概率分布。每轮第一名置信度不低于 75% 才判定相符或不符，多数轮一致才得出结论，否则为「置信度不足」（不触发自动停用）。参考库随插件版本内置。',
      rounds: '采样强度',
      roundsHint: '每轮 3 道题；单模型 1 轮约消耗 3k 输出 tokens。',
      schedule: '检测周期（平台内置定时器）',
      scheduleHint: '由平台集群定时任务调度，多节点不重复执行，可在「系统 → 定时任务」查看。',
      cron: 'Cron 表达式',
      cronPlaceholder: '0 3 * * *',
      cronHint: '5 段 Cron 表达式，按 UTC 时间执行。',
      cronInvalid: 'Cron 表达式需要 5 段（分 时 日 月 周）。',
      triggerOnAdd: '新纳入规则时自动首检一次',
      triggerOnAddHint: '新增分组规则、单账号配置或新模型后，立即为新纳入的账号与模型排队检测一次。',
      autoDisable: '自动停用指纹不符账号',
      autoDisableHint: '开启后，检测到某个模型指纹不符时自动将该账号置为自动停用；重测全部相符后自动解除。遵守账号与全局的自动停用开关，不覆盖手动停用。'
    },
    rounds: { '3': '标准 3 轮投票（9 题/模型 · 推荐）', '1': '快速 1 轮（3 题/模型）' },
    roundsN: '{n} 轮投票',
    everyN: '每 {every}',
    schedule: {
      off: '关闭定时（仅手动）',
      '6h': '每 6 小时',
      '12h': '每 12 小时',
      '24h': '每 24 小时',
      '168h': '每 7 天',
      cron: '自定义 Cron（UTC）'
    },
    groups: {
      title: '分组检测规则',
      hint: '指定分组（该分组全部原生可用渠道，或勾选分组下特定渠道）以及要检测的模型；多条规则命中同一账号时模型取并集。',
      add: '添加分组规则',
      empty: '还没有分组检测规则',
      col: { group: '目标分组', scope: '作用渠道范围', models: '检测模型', verifier: '验证组件' },
      scopeAll: '分组全部可用渠道',
      scopeAccounts: '特定渠道 {n} 个',
      defaultVerifier: '默认',
      removeConfirm: '删除分组 {name} 的检测规则？已有检测结果会在下次检测时清理。'
    },
    accounts: {
      title: '账号单独配置',
      hint: '为特定账号单独指定要检测的模型或豁免检测，优先级高于分组规则；也可在账号详情的「模型检测」标签页里配置。',
      add: '添加单账号配置',
      empty: '还没有单账号配置',
      col: { account: '账号', protocol: '原生协议', mode: '配置方式', models: '检测模型' },
      remove: '移除覆盖',
      removeConfirm: '移除账号 {name} 的单独配置？移除后跟随所属分组规则。'
    }
  },
  groupModal: {
    titleAdd: '添加分组检测规则',
    titleEdit: '编辑分组检测规则',
    group: '分组',
    groupPlaceholder: '选择分组',
    nativeCount: '{n} 个原生对话协议渠道',
    scope: '作用渠道范围',
    scopeAll: '全部原生可用渠道',
    scopeAccounts: '勾选该分组下特定渠道',
    scopeAllHint: '当前覆盖 {n} 个原生暴露对话协议的渠道，之后加入分组的渠道也会自动纳入。',
    noNative: '不支持原生对话协议，无法检测',
    noAccounts: '该分组下没有账号',
    models: '检测模型',
    modelsHint: '候选为所选渠道原生可服务的模型；账号不服务的模型会被跳过。',
    verifier: '验证组件',
    save: '保存规则',
    needGroup: '请选择分组',
    needAccounts: '请至少勾选一个可检测的渠道',
    needModels: '请至少选择一个检测模型'
  },
  overrideModal: {
    titleAdd: '添加单账号配置',
    titleEdit: '编辑单账号配置',
    account: '账号',
    accountPlaceholder: '选择原生暴露对话协议的账号',
    mode: '配置方式',
    exemptHint: '豁免后本账号不再检测任何模型，也不会因指纹不符被自动停用。',
    save: '保存',
    needAccount: '请选择账号'
  },
  chip: {
    label: '指纹不符 {n}',
    title: '存在指纹不符模型的账号；点击只看这些账号，再点清除'
  },
  card: {
    title: '指纹核对（{m}/{t} 相符）',
    mismatched: '{n} 个不符',
    low_confidence: '{n} 个置信度不足',
    insufficient: '{n} 个样本不足',
    top: '最高: {model} ({p})',
    results: '查看检测结果'
  },
  acct: {
    summary: '指纹 {m}/{t} 相符',
    detail: '（{x} 不符 · {y} 待检测）',
    source: '配置来源：{v}',
    sources: { follow: '跟随分组规则', custom: '本账号单独配置', exempt: '本账号已豁免', none: '未纳管' },
    configure: '单独配置本账号模型',
    collapse: '收起',
    runAll: '立即检测本账号',
    panelTitle: '单独指定本账号要检测的模型（覆盖分组规则）',
    followHint: '使用本账号所属分组的检测规则。',
    save: '保存本账号配置',
    saved: '已保存本账号配置',
    empty: '本账号没有需要检测的模型',
    emptyExempt: '本账号已豁免，不检测任何模型'
  },
  history: {
    title: '最近检测明细',
    description: '每个模型保留最近 5 次检测：各轮判定、每道题的回答原文（每条最多 64 KB）、结束原因与检测器诊断。',
    loadFailed: '加载检测明细失败',
    empty: '还没有检测明细',
    round: '第 {n} 轮',
    vote: { matched: '相符', mismatched: '不符', low_confidence: '置信度不足' },
    analysis: { scored: '已校准', partial: '仅排名', unscorable: '无法评分', not_model: '不像模型回答' },
    top: '第一名 {model} {p}',
    noProbability: '无置信度',
    sample: '第 {n} 题 · 要求 {count} 个数',
    attempts: '发送 {n} 次',
    attempt: '第 {n} 次',
    accepted: '有效',
    refused: '无效',
    parsed: '数字 {p}，至少 {min}',
    finish: '结束原因 {v}',
    tokens: 'tokens 输入 {i} / 输出 {o}',
    answer: '回答原文',
    truncated: '原文 {n} 字节，只保存前 64 KB'
  }
}

const en: typeof zh = {
  title: 'Model Verification',
  subtitle: 'Only for accounts natively serving an OpenAI / Anthropic / Gemini chat protocol (never through a converted protocol): a pluggable verifier checks the model fingerprint and the account pages show the result.',
  refresh: 'Refresh',
  actionFailed: 'Action failed',
  cancel: 'Cancel',
  save: 'Save',
  discard: 'Discard',
  edit: 'Edit',
  remove: 'Remove',
  sep: ', ',
  tabs: { status: 'Results', config: 'Configuration', ModelCheckAccountTab: 'Model verification' },
  state: {
    matched: 'Fingerprint matched',
    mismatched: 'Fingerprint mismatched',
    low_confidence: 'Low confidence',
    insufficient: 'Insufficient samples',
    pending: 'Pending',
    running: 'Checking',
    error: 'Failed'
  },
  votes: {
    matched: 'Matched {m}/{n}',
    mismatched: 'Mismatched {m}/{n}',
    all: 'Matched {m} · mismatched {x} · low confidence {l} (of {n} rounds)'
  },
  badge: {
    matched: '✓ Fingerprint {m}/{t}',
    mismatched: '✗ Fingerprint {m}/{t}',
    unknown: '? Fingerprint {m}/{t}',
    running: 'Checking {m}/{t}'
  },
  run: {
    now: 'Check now',
    retest: 'Recheck',
    filtered: 'Check filtered now',
    filteredConfirm: 'Check the {n} filtered (account, model) pairs now? The checks are queued in the background and use these accounts’ quota.',
    noAccounts: 'No account matches the search',
    queued: 'Queued for checking: {n}'
  },
  source: { account: 'Account override', group: 'Group {name}' },
  stats: {
    total: 'Covered',
    matched: 'Fingerprint matched',
    mismatched: 'Fingerprint mismatched',
    low_confidence: 'Low confidence',
    insufficient: 'Insufficient samples',
    pending: 'Pending'
  },
  filter: {
    all: 'All',
    group: 'Group',
    account: 'Account',
    accountPlaceholder: 'Account name or ID',
    accountChip: 'Account: {name}',
    model: 'Claimed model',
    state: 'State',
    search: 'Search',
    clear: 'Clear'
  },
  status: {
    loadFailed: 'Failed to load the results',
    empty: 'No result matches',
    col: {
      account: 'Account',
      protocol: 'Native protocol',
      source: 'Rule source',
      model: 'Claimed model',
      state: 'Result',
      top: 'Most likely model and probability',
      checked: 'Last checked'
    },
    top3: 'Top-3: {list}',
    noConfidence: 'Confidence unavailable · based on {n}/{total} valid samples',
    meanHint: 'The mean over the calibrated rounds, for reference; the verdict is the vote of the rounds (a round judges when its top model has 75% or more)',
    reference: 'Reference data {v}',
    running: 'Checking…',
    notRun: 'Not checked yet',
    never: 'Never'
  },
  models: { none: 'No model to verify; type a model ID', placeholder: 'Add model IDs, comma separated', add: 'Add' },
  mode: { follow: 'Follow its groups’ rules', custom: 'Own models', exempt: 'Exempt (not checked)' },
  cfg: {
    loadFailed: 'Failed to load the configuration',
    readonly: 'You may not manage model verification; the configuration is read-only.',
    saved: 'Configuration saved',
    unsaved: 'The verifier and default strategy have unsaved changes',
    strategy: {
      title: 'Verifier and default strategy',
      hint: 'Only accounts natively declaring and serving a chat protocol are checked; the challenges go out through the core over the account’s own relay path, and no credential leaves this node.',
      enabled: 'Enable model verification',
      enabledHint: 'Off: no scheduled checks and no automatic disabling; existing results are kept.',
      verifier: 'Default verifier',
      verifierHint: 'Computes the probability of each candidate model locally. A round judges matched or mismatched only when its top model has 75% or more, and a majority of the rounds decides; otherwise the result is “low confidence” (no automatic disable). The reference data is built into the plugin version.',
      rounds: 'Sampling',
      roundsHint: '3 challenges per round; one round of one model takes about 3k output tokens.',
      schedule: 'Schedule (platform task)',
      scheduleHint: 'Run as a platform cluster task: never twice across nodes, listed under System → Scheduled tasks.',
      cron: 'Cron expression',
      cronPlaceholder: '0 3 * * *',
      cronHint: 'Five-field cron expression, in UTC.',
      cronInvalid: 'A cron expression has 5 fields (minute hour day month weekday).',
      triggerOnAdd: 'Check once when newly covered',
      triggerOnAddHint: 'After a new group rule, account override or model, queue one check of the accounts and models it newly covers.',
      autoDisable: 'Disable mismatched accounts automatically',
      autoDisableHint: 'On: an account with a model whose fingerprint does not match is disabled automatically, and enabled again once a recheck matches every model. Follows the account and global automatic-disable switches and never overrides a manual disable.'
    },
    rounds: { '3': 'Standard: 3 voting rounds (9 challenges per model, recommended)', '1': 'Quick: 1 round (3 challenges per model)' },
    roundsN: '{n} voting rounds',
    everyN: 'Every {every}',
    schedule: {
      off: 'Off (manual only)',
      '6h': 'Every 6 hours',
      '12h': 'Every 12 hours',
      '24h': 'Every 24 hours',
      '168h': 'Every 7 days',
      cron: 'Custom cron (UTC)'
    },
    groups: {
      title: 'Group rules',
      hint: 'A group (all its accounts natively serving a chat protocol, or the ones ticked) and the models to verify; rules covering one account add up their models.',
      add: 'Add group rule',
      empty: 'No group rule yet',
      col: { group: 'Group', scope: 'Accounts', models: 'Models', verifier: 'Verifier' },
      scopeAll: 'All eligible accounts of the group',
      scopeAccounts: '{n} chosen accounts',
      defaultVerifier: 'Default',
      removeConfirm: 'Remove the rule of group {name}? Its results are cleaned up at the next check.'
    },
    accounts: {
      title: 'Account overrides',
      hint: 'Models of one account of its own, or an exemption, before any group rule; also set in the account detail’s Model verification tab.',
      add: 'Add account override',
      empty: 'No account override yet',
      col: { account: 'Account', protocol: 'Native protocol', mode: 'Mode', models: 'Models' },
      remove: 'Remove override',
      removeConfirm: 'Remove the override of account {name}? It then follows its groups’ rules.'
    }
  },
  groupModal: {
    titleAdd: 'Add group rule',
    titleEdit: 'Edit group rule',
    group: 'Group',
    groupPlaceholder: 'Choose a group',
    nativeCount: '{n} accounts with a native chat protocol',
    scope: 'Accounts',
    scopeAll: 'All eligible accounts',
    scopeAccounts: 'Chosen accounts of the group',
    scopeAllHint: 'Covers {n} accounts natively serving a chat protocol now; accounts joining the group later are covered too.',
    noNative: 'No native chat protocol, cannot be verified',
    noAccounts: 'The group has no account',
    models: 'Models to verify',
    modelsHint: 'The candidates are the models the chosen accounts natively serve; a model an account does not serve is skipped.',
    verifier: 'Verifier',
    save: 'Save rule',
    needGroup: 'Choose a group',
    needAccounts: 'Tick one account that can be verified at least',
    needModels: 'Choose one model at least'
  },
  overrideModal: {
    titleAdd: 'Add account override',
    titleEdit: 'Edit account override',
    account: 'Account',
    accountPlaceholder: 'Choose an account natively serving a chat protocol',
    mode: 'Mode',
    exemptHint: 'An exempt account checks no model and is never disabled for a mismatch.',
    save: 'Save',
    needAccount: 'Choose an account'
  },
  chip: {
    label: 'Mismatch {n}',
    title: 'Accounts with a model whose fingerprint does not match; click to list only them, again to clear'
  },
  card: {
    title: 'Fingerprint check ({m}/{t} matched)',
    mismatched: '{n} mismatched',
    low_confidence: '{n} with low confidence',
    insufficient: '{n} with insufficient samples',
    top: 'Top: {model} ({p})',
    results: 'View results'
  },
  acct: {
    summary: 'Fingerprint {m}/{t} matched',
    detail: '({x} mismatched · {y} pending)',
    source: 'Configured by: {v}',
    sources: { follow: 'its groups’ rules', custom: 'this account’s override', exempt: 'exempt', none: 'not covered' },
    configure: 'Set this account’s models',
    collapse: 'Collapse',
    runAll: 'Check this account now',
    panelTitle: 'Models of this account to verify (before group rules)',
    followHint: 'Uses the rules of the groups the account is in.',
    save: 'Save account settings',
    saved: 'Account settings saved',
    empty: 'No model of this account to verify',
    emptyExempt: 'This account is exempt and checks no model'
  },
  history: {
    title: 'Recent verification details',
    description: 'The last 5 verifications of each model: each round’s decision, every answer (up to 64 KB each), its finish reason and the detector’s diagnostics.',
    loadFailed: 'Failed to load the details',
    empty: 'No verification details yet',
    round: 'Round {n}',
    vote: { matched: 'Matched', mismatched: 'Mismatched', low_confidence: 'Low confidence' },
    analysis: { scored: 'Calibrated', partial: 'Ranking only', unscorable: 'Unscorable', not_model: 'Not like a model' },
    top: 'Top {model} {p}',
    noProbability: 'no confidence',
    sample: 'Challenge {n} · {count} numbers asked',
    attempts: 'Sent {n} times',
    attempt: 'Send {n}',
    accepted: 'Valid',
    refused: 'Invalid',
    parsed: '{p} numbers, {min} needed',
    finish: 'Finish reason {v}',
    tokens: 'Tokens in {i} / out {o}',
    answer: 'Answer',
    truncated: '{n} bytes; the first 64 KB are kept'
  }
}

export default { zh, en }
