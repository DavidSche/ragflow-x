/**
 * Error code → Chinese display message mapping.
 *
 * The backend returns English error messages in the response envelope.
 * This map provides user-facing Chinese translations keyed by business
 * error code.
 *
 * A code belongs here only if it means exactly one thing. Codes the backend
 * uses as generic buckets are deliberately absent, so the specific backend
 * detail wins by construction instead of being overwritten by a canned
 * sentence:
 *
 *   40000   handler-level "invalid request" bucket (field-specific details)
 *   40060   gateway "invalid body" bucket
 *   404     one detail per entity (chat, dataset, agent, …)
 *   50266   webhook-proxy "engine unreachable / unreadable answer" bucket (doc/372 §9:
 *           at least three meanings — the credential answer did not arrive, was not an
 *           envelope, or carried no credential — so the panel quotes the engine's own
 *           `message` and the gateway's `trace_id` instead of one canned sentence)
 *
 * `40085` used to be in that group (18 unrelated messages on one code, see
 * doc/294) until the backend split it: 40085 is Role-only again and the
 * request-precondition family moved to 41100-41199 (go `httperr/codes.go`).
 *
 * Keep this file in sync with doc/specification/12_前后端接口交互规范.md §2.2.
 */

const ERROR_MESSAGES: Record<number, string> = {
  // ── 400xx — 参数/验证错误 ──────────────────────────
  // 40000 / 40060 are generic buckets and stay out of this table on purpose.
  40001: "用户名至少需要 3 个字符",
  40003: "服务地址和 API Key 为必填项",
  40010: "数据集名称不能为空",
  40020: "用户名和密码为必填项",
  40021: "该角色不可分配",
  40022: "用户名已存在",
  40024: "密码至少需要 8 个字符",
  40026: "邮箱已存在",
  40025: "无效的状态值",
  40030: "提供商名称和类型为必填项",
  40031: "provider_id、model_alias 和 target_model 为必填项",
  40040: "实例名称为必填项",
  40041: "模型名称为必填项",
  40050: "团队名称不能为空",
  40060: "无效的请求体",
  40061: "模型名称为必填项",
  40070: "项目名称不能为空",
  40080: "角色名称不能为空",
  40081: "无效的角色范围",
  40082: "内建角色不可修改或删除",
  40083: "角色已分配给用户，不可删除",
  40084: "角色下有子角色，不可删除",
  40085: "角色不能是自身的父角色",
  40086: "父角色不存在",
  40087: "智能体名称不能为空",
  40088: "智能体 DSL 不能为空",
  40089: "仅允许删除已完成、失败或停止的任务",
  40095: "记忆名称不能为空",
  40096: "用户输入和智能体回复为必填项",
  40097: "记忆类型不能为空，且必须包含原始记忆",
  40098: "请选择嵌入模型",
  40099: "画布存在无法运行的问题，请按提示修改后再发布",

  // ── 401xx — 认证错误 ───────────────────────────────
  401: "认证信息异常，请重新登录",
  40101: "用户名或密码错误",

  // ── 401xx — Answer Delivery 契约、知识影响面与 OIDC（doc/118 F-16）──
  40120: "回答快照或导出请求参数不完整",
  40121: "回答状态无效",
  40122: "完成原因无效",
  40123: "回答生命周期状态无效",
  40130: "导出请求无效或缺少可导出的回答快照",
  40131: "导出格式不支持",
  40132: "PDF 渲染器未配置字体，请联系管理员",
  40133: "导出任务失败或已过期，请重试",
  40134: "回答快照 schema 版本不受支持",
  40140: "知识影响面报告参数无效",
  40141: "重复候选参数无效，需填写来源、候选及至少一个理由",
  40142: "重复治理决策参数无效，需填写关系类型与备注",
  40143: "替代关系处置失败，需在证据中提供数据集信息",
  40150: "OIDC 登录未配置，请联系管理员",
  40151: "OIDC 回调状态校验失败，请重新发起登录",
  40032: "模型类型不在默认模型可选范围内",
  40037: "该模型不在当前租户的模型清单中，不能设为默认",
  40038: "该模型的类型与目标默认类型不一致",
  40035: "当前 RAGFlow 版本不支持该模型的默认类型",
  40036: "缺少 expected_model_id，请先读取当前默认模型后再提交",

  // ── 411xx — 请求前置校验（原 40085 的多语义拆分，go httperr/codes.go）──
  41101: "应用类型必须是 chat、search 或 agent",
  41102: "实例化需要选择项目",
  41103: "只有已发布的场景模板可以实例化",
  41104: "该场景模板不支持所选的实例化形态",
  41105: "该模板没有智能体画布，请选择对话或检索形态",
  41106: "模板内容声明的形态与所选形态不一致",
  41110: "更新场景模板必须提交内容",
  41111: "模板建议的数据集未找到",
  41112: "骨架 id 必须形如 <source>:<upstream_id>",
  41113: "不支持该骨架来源",
  41114: "模板需要的能力在本工作区没有默认模型",
  41120: "数据集不在当前工作区",
  41121: "引擎尚未注册嵌入模型，请先配置默认嵌入模型",
  41122: "没有可更新的字段",
  41130: "相邻审批步骤不能由同一人审批",
  // A malformed batch decision used to borrow 40101, which this table maps to
  // "用户名或密码错误" — and a 401 also drops the session, so typing a bad batch
  // logged the operator out. The code is now its own (doc/develop/332).
  41131: "批量审批请求不合法：决定只能是同意或拒绝，一次 1–100 条且 id 不能重复",
  41140: "引擎拒绝了这个请求",
  // A duplicate Search App name is fixable by the operator (rename it), so the
  // sentence points at the name field. RAGFlow reports it as HTTP 200 + code 102
  // on `PUT /searches/<id>` only — `POST` accepts the duplicate
  // (doc/304 §4 E169).
  41141: "已存在同名搜索应用（RAGFlow 不允许重名），请换一个名称后重试",
  41150: "该 API Key 已吊销或已轮换，不能再轮换",
  41160: "父角色选择会造成角色继承成环，请换一个父角色",
  // Role preconditions that used to borrow 40087–40090, which already meant
  // "智能体名称不能为空" / "智能体 DSL 不能为空" / task and document messages.
  41161: "父角色与角色的作用域不一致，工作区角色和平台角色不能互相继承",
  41162: "父角色属于其他工作区，不能选作父角色",
  41163: "角色下还有子角色，改作用域前请先把子角色挂到其他父级",
  41164: "提交的权限项不在权限目录内，请刷新后重新选择",
  41165: "平台工作区不可改名、停用或删除",
  41166: "工作区仍有用户、团队或数据集，需确认强制删除后才能删除",
  41167: "该操作需要审批流，但当前未启用审批流",
  // M2.5 route evaluation. Three refusals, three remedies; they used to share two
  // numeric codes with other domains — 40101 (login, at 401: a missing question text
  // cleared the session) and 40100/40102 (approval delegation and policy targets).
  41170: "路由评测请求没有带来任何用例，请至少给一条问题与期望路由",
  41171: "路由评测用例缺少问题文本",
  41172: "路由评测用例的 expected_kind 只能是 chat 或 agent",

  // 41190-41193: 状态与发布拒绝（333）。这四个以前用的是「同码两状态」的旧码：
  // 预检否决原本是 400（40076，读起来像「你的请求写错了」），任务迁移是 409
  // （40098，设置校验），数据源已绑是 409（40331，字段不可改），MCP 未开放是 501
  // （40132，计算器）。客户端先看状态再看码，所以旧写法必然对其中一半说谎。
  41190: "生产发布被引擎版本预检否决：当前引擎版本未被验证过，需先重新演练版本带",
  41191: "该数据源已被本工作区的另一个连接器占用，请先解绑原连接器再绑定",
  41192: "知识任务当前状态不允许迁移到请求的状态，请刷新后按流转顺序操作",
  41193: "本次发布未开放 MCP 工具执行，请改用已开放的工具类型",
  // 41194-41195: 发布意图的两个 409（P1b）。它们不是同一件事：前者说「阻塞原因
  // 不是批准能解决的」（等解析完成，或去刷新 ACL），后者说「已经没有可决策的意图」。
  41194: "该发布意图仍被阻塞，且这个原因不能由人工批准越过，请先完成对应的工作（解析、重试或刷新 ACL）",
  41195: "该发布意图不是阻塞态（已执行、已失败或被更新的意图取代），无需决策",
  // 41196-41197: 人工释放发布尝试的两个 409（D2，doc/366）。同样是「不行」，补救
  // 完全不同：前者说「这一行现在不归你管」（被拦的意图走决策端点，在飞的留给
  // 对账器），后者说「你声明的结论引擎不承认」——要么去核对 RAGFlow 的元数据与
  // 启用位，要么等对账器把这一行交回给你。
  41196: "该发布尝试不在等待人工释放的状态：被拦住的意图请走决策端点，仍在处理中的请等待对账器",
  41197: "引擎实际状态不支持你声明的结论，请重新核对 RAGFlow 的元数据与文档启用位",
  // 41173-41176: 知识源删除闭环的三个 409（B-2，doc/371 §2）。它们此前是裸字面量——
  // 服务端写的是数字，客户端翻译表里没有它们，操作者只能看到服务端的英文原话。
  // 41173 是「这次批量删除太大，需要人确认」，41174 与 41176 都发生在恢复入口：
  // 前者说「观察期已过或引擎文档已被清理」（补救只有重扫），后者说「这行不是被删掉
  // 的源，或它的 revision 不在可上线状态」（不是可重试的瞬时错误）。
  41173: "本次扫描判定删除的源过多（超过在线源数量的 20%，或一次超过 100 个），已拒绝执行；确认无误后请分批重新扫描",
  41174: "该源的观察期已过或引擎文档已被清理，恢复不再可能，请重新扫描该源",
  41176: "该源当前不是被删除的状态，或它对应的版本不在可上线状态，恢复对它不适用",
  // 40349 — 连接器控制面段（doc/410 §8.7）第一个进本表的码，也是那一段唯一的 409。
  // 40341–40343 与 40345–40348 故意不进（40344 是后来补的例外，见下一条）：它们的
  // 正文已经带字段级细节（哪张表、哪一列、哪条规则），一句罐头中文只会盖掉它。
  // 40349 的正文只说「哪张表、几篇在用文档」，而补救动作（去下线这张表，而不是把它
  // 从表配置里删掉）是客户端唯一该说的一句话（doc/410 §13 Q11）。
  40349: "这张表还有在用文档，不能直接从表配置里删掉；请在连接器详情页用「下线这张表」（POST /api/v1/connectors/{id}/tables/retire）",

  // 40344 — 那一段的第二个例外，也是上面那条规则的反例：它只在「表数超过单连接器
  // 上限」一个语义上发出（三个发出点都在数表；预算闸走 40341 / 40332），但其中两条
  // 路径（保存连接器、详情页纳入第 101 张）的正文只有一句英文，不带表名也不带数字
  // （只有保存路径会接上「101 > 100」）。上限是多少、该拆还是该收窄，正是操作者唯一
  // 要知道的事，所以由本表补；数字与服务端 connectorValidateMaxTables 同源
  // （doc/410 §8.8，向导侧读 tableStepState 的 MAX_TABLES）。
  40344: "一张连接器最多 100 张表，请拆成两个连接器，或先只绑用得上的表",

  // 46xxx — 知识更新与新鲜度（doc/306 P0b，doc/develop/342 首次启用该段）。
  // 这一段此前是「已授予以便将来使用」的空段：队列里每一种拒绝都由 Worker 自己
  // 用事件状态回答（failed / ignored），客户端看不到。两个人工裁决改变了这一点，
  // 所以 46002/46003 是该段真实的返回点，句子也只覆盖这两种拒绝：只有失败态的事件
  // 可以重投，也只有失败态的事件可以终止。两者必须是两句——两个按钮在同一行并排，
  // 共用一句会让人以为自己按的是另一个。404 不进表，detail 总比一句通用话更准确。
  46002: "该变更事件不是失败态，不能重投，请刷新后查看当前状态",
  46003: "该变更事件不是失败态，不能终止，请刷新后查看当前状态",

  // 41199 — 分级路由规则（G8，doc/develop/419 row 11）。一句写清楚三个字段各自
  // 的合法范围：操作者在「分级路由」面板上按保存时，要知道是哪一个旋钮拧错了，
  // 而不是「有东西不合法」。
  41199: "分级路由规则不合法：密级必须是 public/internal/restricted/confidential 之一，检索深度上限不能为负，相似度阈值必须落在 0 到 1 之间",

  // 41180 — 知识治理版本冲突（doc/develop/435）。409 且 data 带最新只读视图；
  // 没有 force override，操作者刷新后重新确认。
  41180: "治理版本已变化，请刷新最新视图后重试",

  // 41181 — 知识变更影响报告检索预检门禁（C2）。409；HIGH/CRITICAL 影响面最新报告
  // 的检索预检为 failed/unavailable 时阻止验证/审批，显式接受风险或重跑检索快筛可放行。
  41181: "最新影响面报告的检索预检未通过：请重新执行检索快筛，或显式接受风险后再继续",

  // 412xx — 文档修订生命周期（doc/411 M1 / N-02）。这一段是回滚专用的：两个码都是
  // 409，但补救完全不同，所以不能合并成一句。41201 说「你要下线的那个版本还有人在
  // 引用，重读一下数字再确认一遍」——按下的还是同一个按钮；41202 说「这个版本的源
  // 已被扫描移除，只能去已移除源面板，在观察期内恢复」——按钮在另一个页面，时间线
  // 不是绕过观察期的第二条路。合并会把操作者送到错误的界面。
  41201: "要回滚上线的旧版本仍被问答引用：请重读引用数并在确认后再次回滚",
  41202: "该版本对应的源已被扫描移除，不能从时间线回滚；请到「已移除源」面板在观察期内恢复",

  // 413xx — 数据范围授权（doc/develop/450 G1）。这一段是第二层数据可见/可用授权：
  // 与 RBAC 的「角色不能做」分开，句子里直接说明补什么（激活/刷新/重新审批/证据）。
  41301: "数据范围授权状态尚未初始化，已按默认拒绝处理；请由治理管理员完成显式激活",
  41302: "数据范围授权版本已变化，请重新读取最新策略后再提交",
  41303: "同一数据范围授权键已存在且元数据不同，不能覆盖；请撤销后重新申请审批",
  41304: "该数据范围授权已到期，需重新申请并审批，不能按幂等重放续期",
  41310: "该数据范围扩权或例外必须取得已通过的共享审批，审批缺失或不可用时默认拒绝",
  41311: "紧急例外不能覆盖显式 deny，或当前范围与审批不一致",
  41312: "来源不具备可证明的数据集级透传资格，按默认拒绝处理",
  41313: "审批对象与例外类型不匹配：透传例外与紧急例外不可互相替代",
  41314: "历史会话来源或助手关联关系已无法核实，拒绝继续使用该上下文",
  41315: "无权查询授权解释；普通用户仅返回不泄露对象存在性的通用拒绝",
  41316: "当前数据范围策略未授予该对象访问权，已按默认拒绝处理",

  // 414xx — 临时附件票据（doc/develop/448 §3.2 G2）。临时附件不是知识资产：上传、
  // 一次性消费、按 Idempotency-Key 重放与孤儿补偿各有补救动作，因此独立成段；句子里
  // 直接告诉调用方是重新上传、换请求键、等待还是确认提取范围。
  41401: "上传的临时附件缺少文件名",
  41402: "临时附件内容为空，无法上传",
  41403: "临时附件超过 20MB 上限，不支持更大文件；请拆分或改用知识库导入",
  41404: "该文件类型不支持作为临时附件，仅支持 txt、md、csv、json、log、html、htm、docx",
  41405: "临时附件无法提取文本，请检查文件是否损坏或换用纯文本格式",
  41406: "临时附件中没有可提取的文本内容",
  41407: "上传对话附件必须指定 chat_id",
  41408: "上传智能体附件必须指定 agent_id",
  41409: "当前上下文包含受限或机密知识库，暂不允许使用临时附件",
  41417: "请求中的附件缺少上传票据 upload_ticket，请重新上传后再发送",
  41410: "附件票据无效、重复或已不可用于本次发送，请重新上传",
  41411: "附件用途无效，只能是 chat_attachment 或 agent_attachment",
  41412: "请求头与请求体的智能体运行标识不一致，请使用同一次运行的标识",
  41413: "携带附件的发送请求必须提供 Idempotency-Key 幂等键",
  41414: "Idempotency-Key 必须是不超过 128 个字符的可打印 ASCII 字符串",
  41415: "附件只完成部分提取，必须显式确认提取范围并回传票据中的 extraction_digest",
  41416: "回传的 extraction_digest 与已上传文件的权威提取摘要不一致",
  41421: "该 Idempotency-Key 已被不同请求使用；幂等键只能重放原始请求",
  41422: "该附件请求的结果快照已过期，不能重放；请重新上传并发送",
  41423: "附件结果快照与原始请求不一致或已损坏，拒绝重放",
  41424: "该附件票据已被其他请求消费，不能再次使用；请重新上传",
  41425: "同一附件请求正在处理中，请等待当前请求完成后再重试",
  41426: "当前请求已失去附件消费租约，结果未写入；请重新发送",
  41427: "该附件请求此前已失败，不能重放；请重新上传生成新票据并使用新的请求键",
  41430: "附件孤儿补偿通道不可用，已拒绝上传以避免产生无法清理的临时文件",
  41431: "附件票据签名失败，未返回可用票据；请稍后重试",
  41432: "附件票据写入失败，已进入孤儿补偿流程；请稍后重新上传",

  // ── 409xx — 资源冲突 ───────────────────────────────
  40920: "企业微信回调重复，请勿重复提交",

  // ── 403xx — 授权错误 ───────────────────────────────
  403: "权限不足，无法执行此操作",
  40301: "所属工作区已停用，请联系管理员",

  // ── 404xx — 资源不存在 ─────────────────────────────
  40400: "工作区不存在",
  // 404 stays out of this table: the detail names the entity (chat, dataset,
  // agent, …) and is always more accurate than one generic sentence.

  // ── 409xx — 资源冲突 ───────────────────────────────
  40901: "系统已经初始化，不可重复操作",
  40909: "审批状态已变更，请刷新后重试",
  40911: "名称已存在，请更换后重试",
  40903: "平台管理员不可删除",
  40904: "平台管理员信息不可修改",
  40905: "不可移除或禁用最后一个工作区管理员",
  40906: "不可修改自己的角色",
  40907: "不可修改自己的状态",
  40908: "不可删除自己",
  40930: "发布操作状态冲突，请刷新后重试",
  40933: "仅失败的导出任务可以重试",
  40912: "默认模型已被其他人修改，请刷新后重试",
  40913: "另一个默认模型设置操作正在进行，请稍后重试",
  // 40294 is the expired-source-tombstone refusal: the document's source was
  // removed and the observation window is over, so deletion is a governance
  // decision. The old flow answered this with no way to act on it, which is why
  // the message names the two real options instead of a code.
  40294: "该文档的源文件已移除且观察期已过，删除需要文档治理审批；请发起删除审批，或联系治理负责人",

  // ── 429xx — 限流 ───────────────────────────────────
  429: "请求过于频繁，请稍后重试",
  42971: "请选择通知通道",
  42972: "通知服务未启用",
  42973: "已成功的通知无需重试",
  42974: "通知正在投递，请稍后重试",

  // ── 500xx/502xx — 服务端/上游错误 ─────────────────
  413: "文件超过上传上限，请压缩或拆分后重试",
  41300: "文件超过上传上限，请压缩或拆分后重试",
  500: "服务器内部错误，请联系管理员",
  50206: "引擎接受了删除，但文档仍在列表中：请刷新确认，必要时使用「清理过期墓碑」",
  50256: "设置默认模型失败，请查看 RAGFlow 返回的原因后重试",
  50257: "无法确认默认模型是否已设置，请刷新查看当前状态后再决定",
  50258: "写锁连接不可用，请稍后重试",
  50259: "写锁执行失败，请稍后重试",
  // 发布到引擎的两个新拒绝：一个说目标文档开关没打开（发布被扣住，不是失败），
  // 一个说恢复时没能把历史文档重新打开（修订已切回，但检索暂时还看不到它）。
  50330: "恢复成功，但引擎未接受重新启用该文档；请检查文档状态后再决定是否重试",
  50331: "引擎未确认目标文档已启用，发布已暂停；系统会自行核对，请勿重复提交发布",
  50293: "读取默认模型失败，暂无法确认当前状态",
};

/**
 * Literal English details the backend emits for flows a user can actually hit.
 * Only exact or anchored matches live here: a rough match would be the same
 * class of bug as an overloaded code map. Anything unmatched keeps the raw
 * detail, which is still more accurate than a wrong Chinese sentence.
 */
const EXACT_DETAIL_MESSAGES: Record<string, string> = {
  "role cannot be its own parent": "角色不能是自身的父角色",
  "parent role not found": "父角色不存在",
  "the same user cannot approve adjacent steps": "相邻审批步骤不能由同一人审批",
  "dataset not found": "数据集不存在或当前范围不可访问",
  "agent not found": "智能体不存在",
  // The canvas-gone sentence (internal/service/agent.go agentCanvasGoneMessage) is the
  // one answer every agent-scoped route gives for a local row whose canvas the engine
  // no longer has. Without this line the versions / sessions panels show the backend's
  // English sentence verbatim; the detail page names it in the gone-from-engine panel.
  "agent canvas is gone from the engine: this row is a local leftover": "引擎里已经没有这个画布：这一行是本地残留，请删除该智能体",
  "chat not found": "对话助手不存在",
  "project not found": "项目不存在",
  "tenant not found": "工作区不存在",
  "memory not found": "记忆不存在",
  "search app not found": "检索应用不存在",
  "model provider not found": "模型提供商不存在",
  "document not found": "文档不存在",
  "chunk not found": "切片不存在",
  "role not found": "角色不存在",
  "user not found": "用户不存在",
  "team not found": "团队不存在",
  "approval not found": "审批不存在",
  "evaluation set not found": "评测集不存在",
  "model not found": "模型不存在",
  "api key not found": "API Key 不存在",
  "task not found": "任务不存在",
  "invalid request body": "请求体无效",
  "invalid request": "请求无效",
  "empty file": "文件为空",
  "file is required": "请选择文件",
  "file too large (max 20MB)": "文件过大（上限 20MB）",
  "logo file too large (max 2MB)": "Logo 文件过大（上限 2MB）",
  "unsupported image type": "不支持的图片格式",
  "app_type must be chat, search or agent": "应用类型必须是 chat、search 或 agent",
  "only published scenario templates can be instantiated": "只有已发布的场景模板可以实例化",
  "scenario template does not support chat assistants": "该场景模板不支持对话助手",
  "project_id is required for instantiation": "实例化需要选择项目",
  "payload is required when updating a scenario template": "更新场景模板必须提交内容",
  "skeleton id must be <source>:<upstream_id>": "骨架 id 必须形如 <source>:<upstream_id>",
  "unsupported skeleton source": "不支持该骨架来源",
  "nothing to update: send name, compilation_token_budget or pushdown_enabled":
    "没有可更新的字段：请提交名称、编译预算或推送下推开关",
};

/** Form names the backend puts in app-type sentences, in the operator's words. */
const APP_FORM_LABELS: Record<string, string> = {
  chat: "对话",
  search: "检索",
  agent: "智能体",
};

const DETAIL_PATTERNS: Array<{ pattern: RegExp; render: (match: RegExpMatchArray) => string }> = [
  {
    pattern: /^dataset not found in workspace:\s*(.+)$/,
    render: (m) => `数据集不在当前工作区（${m[1]}），请切换到该工作区或重新创建数据集`,
  },
  {
    pattern: /^no embedding model is registered in the engine/i,
    render: () => "引擎尚未注册嵌入模型，请先在模型管理中配置嵌入模型再创建数据集",
  },
  {
    pattern: /^dataset suggestions not found:\s*(.+)$/,
    render: (m) => `模板建议的数据集未找到：${m[1]}`,
  },
  {
    pattern: /^scenario template does not support (\S+) applications?$/,
    render: (m) => `该场景模板不支持 ${APP_FORM_LABELS[m[1]] ?? m[1]} 形态`,
  },
  {
    pattern: /^scenario pack requires model capabilities with no tenant default:\s*(.+)$/,
    render: (m) => `模板需要这些能力，但本工作区没有对应的默认模型：${m[1]}`,
  },
  {
    pattern: /^this template cannot be instantiated as an agent/i,
    render: () => "该模板没有智能体画布，请选择对话或检索形态",
  },
  // Handler-level validation (code 40000): the detail carries the field name and
  // is the only place the operator can learn which parameter is missing.
  {
    pattern: /^([a-z][a-z0-9_]*) (?:is|are) required$/,
    render: (m) => `缺少必填参数：${m[1]}`,
  },
  {
    pattern: /^(?:invalid|unsupported) .*payload$/,
    render: () => "请求体参数无效或缺少必填字段",
  },
];

/** Translate a backend detail message when we know it verbatim; else "". */
export function translateErrorDetail(detail: string): string {
  const text = detail.trim();
  if (!text) return "";
  const exact = EXACT_DETAIL_MESSAGES[text];
  if (exact) return exact;
  for (const rule of DETAIL_PATTERNS) {
    const match = text.match(rule.pattern);
    if (match) return rule.render(match);
  }
  return "";
}

/** Fallback messages keyed by HTTP status when no code-specific mapping exists. */
const HTTP_STATUS_MESSAGES: Record<number, string> = {
  // status 0 means axios never saw a response: the connection was reset or the
  // request deadline passed. Naming only "network" sent operators to check a link
  // that was fine while a 30s absolute read timeout killed a large upload
  // (doc/350 §3).
  0: "无法连接服务器或请求超时：请检查网络后重试；上传大文件时请换用更稳定的网络",
  400: "请求参数无效",
  401: "登录已过期，请重新登录",
  403: "权限不足，无法执行此操作",
  404: "请求的资源不存在",
  409: "操作冲突，请刷新后重试",
  429: "请求过于频繁，请稍后重试",
  500: "服务器内部错误，请联系管理员",
  502: "网关错误，请稍后重试",
  503: "服务暂不可用，请稍后重试",
};

/**
 * Get the user-facing Chinese message for an error code.
 *
 * Lookup order:
 * 1. Verbatim/anchored translation of the backend detail (most specific; also
 *    the only correct path for the generic 40000/40060/404 buckets, which are
 *    deliberately absent from ERROR_MESSAGES)
 * 2. Business code match — every code in the table means exactly one thing
 * 3. Raw backend detail
 * 4. HTTP status fallback when the backend did not provide a usable message
 */
export function getErrorMessage(
  code: number,
  status: number,
  fallbackMessage: string,
): string {
  if (code === 0 && status === 0) {
    return HTTP_STATUS_MESSAGES[0] ?? fallbackMessage;
  }
  const detail = (fallbackMessage ?? "").trim();
  const translated = translateErrorDetail(detail);
  if (translated) return translated;
  if (ERROR_MESSAGES[code]) return ERROR_MESSAGES[code];
  return detail || HTTP_STATUS_MESSAGES[status] || fallbackMessage;
}

const LOGIN_ERROR_MESSAGES: Record<number, string> = {
  40101: "用户名或密码错误",
  40301: "所属工作区已停用，请联系管理员",
  429: "登录尝试过于频繁，请等待限流窗口结束后再试",
};

const LOGIN_STATUS_MESSAGES: Record<number, string> = {
  400: "登录请求无效，请检查用户名和密码",
  401: "认证信息异常，请重新登录",
  429: "登录尝试过于频繁，请稍后重试",
};

const SETUP_ERROR_MESSAGES: Record<number, string> = {
  40001: "用户名至少需要 3 个字符",
  40002: "密码至少需要 8 个字符",
  40003: "引擎地址和 API Key 为必填项",
};

export function getSetupErrorMessage(
  code: number,
  fallbackMessage: string,
): string {
  return SETUP_ERROR_MESSAGES[code] ?? fallbackMessage;
}

export function getLoginErrorMessage(
  code: number,
  status: number,
  fallbackMessage: string,
): string {
  return LOGIN_ERROR_MESSAGES[code] ?? LOGIN_STATUS_MESSAGES[status] ?? fallbackMessage;
}

