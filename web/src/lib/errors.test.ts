// ScenarioID: SC-FE-DATA-001
import { describe, expect, test } from "vitest";
import {
  getErrorMessage,
  getLoginErrorMessage,
  getSetupErrorMessage,
} from "./errors";

describe("getErrorMessage", () => {
  test("prefers the exact business-code mapping", () => {
    expect(getErrorMessage(40082, 400, "builtin role")).toBe("内建角色不可修改或删除");
    expect(getErrorMessage(429, 429, "rate limited")).toBe("请求过于频繁，请稍后重试");
    expect(getErrorMessage(40101, 401, "invalid username or password")).toBe("用户名或密码错误");
  });

  // doc/118 F-16: newly added answer-delivery / knowledge-ops / release codes
  // must resolve to the Chinese mapping instead of raw backend English.
  test("maps answer delivery, knowledge ops and release conflict codes", () => {
    expect(getErrorMessage(40120, 400, "tenant, session, assistant and request are required")).toBe("回答快照或导出请求参数不完整");
    expect(getErrorMessage(40121, 400, "invalid answer status")).toBe("回答状态无效");
    expect(getErrorMessage(40122, 400, "invalid completion reason")).toBe("完成原因无效");
    expect(getErrorMessage(40123, 400, "invalid answer lifecycle")).toBe("回答生命周期状态无效");
    expect(getErrorMessage(40130, 400, "answer snapshot and supported format are required")).toBe("导出请求无效或缺少可导出的回答快照");
    expect(getErrorMessage(40131, 400, "unsupported export format")).toBe("导出格式不支持");
    expect(getErrorMessage(40132, 400, "pdf renderer requires RGX_EXPORT_PDF_FONT")).toBe("PDF 渲染器未配置字体，请联系管理员");
    expect(getErrorMessage(40134, 400, "unsupported answer schema version")).toBe("回答快照 schema 版本不受支持");
    expect(getErrorMessage(40140, 400, "dataset impact target is required")).toBe("知识影响面报告参数无效");
    expect(getErrorMessage(40141, 400, "duplicate source, candidate and at least one reason are required")).toBe("重复候选参数无效，需填写来源、候选及至少一个理由");
    expect(getErrorMessage(40150, 400, "OIDC login is not configured")).toBe("OIDC 登录未配置，请联系管理员");
    expect(getErrorMessage(40151, 400, "invalid OIDC callback state")).toBe("OIDC 回调状态校验失败，请重新发起登录");
    expect(getErrorMessage(40142, 400, "relation must be duplicate, supersedes, conflicts or related")).toBe("重复治理决策参数无效，需填写关系类型与备注");
    expect(getErrorMessage(40143, 400, "document retirement requires dataset_id evidence")).toBe("替代关系处置失败，需在证据中提供数据集信息");
    expect(getErrorMessage(40920, 409, "duplicate WeCom callback")).toBe("企业微信回调重复，请勿重复提交");
    expect(getErrorMessage(40930, 409, "stale release worker")).toBe("发布操作状态冲突，请刷新后重试");
    expect(getErrorMessage(40933, 409, "only failed export jobs can be retried")).toBe("仅失败的导出任务可以重试");
  });

  // doc/develop/342: the knowledge-freshness band opened with its first client-visible
  // refusal. The same guard as 411xx — a code the console shows must have a Chinese
  // sentence, not the backend's English — plus the control that the band does not leak:
  // an undeclared 46xxx number must still fall through to the backend detail, otherwise
  // the table would be answering for codes nobody minted.
  test("maps the change-event requeue refusal and nothing else in its band", () => {
    expect(getErrorMessage(46002, 409, "change event is published: only failed events can be requeued"))
      .toBe("该变更事件不是失败态，不能重投，请刷新后查看当前状态");
    expect(getErrorMessage(46001, 409, "not minted yet"))
      .toBe("not minted yet");
  });

  // doc/411 T28: the second verdict on the same row (46003). It must not answer with 46002's
  // sentence — the two buttons sit side by side, and reading "cannot requeue" after pressing
  // "terminate" tells the operator their press was the other press.
  test("maps the dismiss refusal to its own sentence, not the requeue's", () => {
    expect(getErrorMessage(46003, 409, "change event is pending: only failed events can be dismissed"))
      .toBe("该变更事件不是失败态，不能终止，请刷新后查看当前状态");
  });

  // doc/410 §13 Q11: shrinking `tables[]` in place is refused with 40349, whose backend
  // body names the table and its document count. The remedy — retire it, do not delete
  // the row — is the one thing that body cannot say, so the code must not fall through.
  test("maps the connector shrink refusal to its remedy", () => {
    expect(
      getErrorMessage(40349, 409, "connector table removal needs the retire endpoint: customers (1 live document(s))"),
    ).toContain("下线");
    expect(getErrorMessage(40349, 409, "x")).not.toBe("x");
  });

  // 40344 is the second exception in doc/410 §8.7's band: on the save and adopt paths
  // its body is one English sentence with no table name and no number, so the ceiling
  // and the two remedies have to come from here (`MAX_TABLES` is the same 100 the
  // server counts with, connectorValidateMaxTables).
  test("maps the connector table-count refusal to its ceiling and remedies", () => {
    const sentence = getErrorMessage(40344, 400, "connector table count exceeds the limit");
    expect(sentence).toContain("100 张表");
    expect(sentence).toContain("拆成两个连接器");
    // The save path's `101 > 100` detail is the only thing the body ever adds, and the
    // remedy — not the arithmetic — is what an operator needs at that moment.
    expect(getErrorMessage(40344, 400, "connector table count exceeds the limit: 101 > 100")).toBe(sentence);
    // The band's neighbours still fall through to the backend detail.
    expect(getErrorMessage(40341, 400, "static rule S2 failed: column nope does not exist")).toBe(
      "static rule S2 failed: column nope does not exist",
    );
  });

  test("preserves detailed backend messages before HTTP fallback", () => {
    expect(getErrorMessage(12345, 403, "denied")).toBe("denied");
    expect(getErrorMessage(99999, 404, "missing resource")).toBe("missing resource");
  });

  test("uses the HTTP status message when backend detail is unavailable", () => {
    expect(getErrorMessage(99999, 404, "")).toBe("请求的资源不存在");
  });

  test("uses a friendly generic message for HTTP 404 business responses", () => {
    expect(getErrorMessage(404, 404, "dataset not found")).toBe(
      "数据集不存在或当前范围不可访问",
    );
  });

  // 4.151 drill 2026-11-17: `40085` carried 18 unrelated messages, so the
  // canned role sentence turned a dataset-scope failure into "角色不能是自身的
  // 父角色". The backend now splits those semantics into 41101-41140, keeping
  // 40085 for Role only (`httperr/codes.go` + `Test40085HasASingleOwner`), so a
  // code → sentence table is safe again.
  test("maps the request-precondition codes that were split out of 40085", () => {
    expect(getErrorMessage(41120, 400, "dataset not found in workspace: e9e52e30092f4a74bb1713a610c5e4e2"))
      .toBe("数据集不在当前工作区（e9e52e30092f4a74bb1713a610c5e4e2），请切换到该工作区或重新创建数据集");
    expect(getErrorMessage(41121, 400, "no embedding model is registered in the engine; add one before creating a dataset"))
      .toBe("引擎尚未注册嵌入模型，请先在模型管理中配置嵌入模型再创建数据集");
    expect(getErrorMessage(41103, 400, "only published scenario templates can be instantiated"))
      .toBe("只有已发布的场景模板可以实例化");
    expect(getErrorMessage(41101, 400, "app_type must be chat, search or agent"))
      .toBe("应用类型必须是 chat、search 或 agent");
    expect(getErrorMessage(41105, 400, "this template cannot be instantiated as an agent: it ships no agent canvas"))
      .toBe("该模板没有智能体画布，请选择对话或检索形态");
    expect(getErrorMessage(41130, 400, "the same user cannot approve adjacent steps"))
      .toBe("相邻审批步骤不能由同一人审批");
    // A malformed batch decision and a missing evaluation question used to answer
    // 401/40101, i.e. "wrong password" plus "drop the session" (doc/develop/332);
    // the three evaluation refusals used to share 40100/40102/40101 with other domains.
    expect(getErrorMessage(41131, 400, "decision must be approve or reject"))
      .toBe("批量审批请求不合法：决定只能是同意或拒绝，一次 1–100 条且 id 不能重复");
    expect(getErrorMessage(41170, 400, "route evaluation cases are required"))
      .toBe("路由评测请求没有带来任何用例，请至少给一条问题与期望路由");
    expect(getErrorMessage(41171, 400, "route evaluation case question is required"))
      .toBe("路由评测用例缺少问题文本");
    expect(getErrorMessage(41172, 400, "route evaluation expected_kind is invalid"))
      .toBe("路由评测用例的 expected_kind 只能是 chat 或 agent");
    // Control: the credential sentence is still keyed by 40101 and only by it.
    expect(getErrorMessage(40101, 401, "invalid username or password")).toBe("用户名或密码错误");
    // 41150 is the credential-lifecycle exception: a 409, not a 400, because "already
    // rotated" is a state conflict. It still belongs to the 411xx precondition block
    // (the request itself is well-formed) so a client can translate it.
    expect(getErrorMessage(41150, 409, "api key has already been rotated"))
      .toBe("该 API Key 已吊销或已轮换，不能再轮换");
  });

  // doc/develop/333 — the last four two-status codes. Each one used to be translatable at
  // two different HTTP statuses, which is impossible for a status-then-code client. The
  // controls below fire the *old* code at the status it keeps, so a rename of the whole
  // family would fail here instead of quietly moving every other caller.
  test("translates the four split codes and keeps the codes they left behind", () => {
    expect(getErrorMessage(41190, 403, "production release blocked by version preflight: x"))
      .toContain("版本预检");
    expect(getErrorMessage(41191, 409, "connector source is already bound"))
      .toContain("另一个连接器");
    expect(getErrorMessage(41192, 409, "invalid knowledge task status transition"))
      .toContain("知识任务当前状态");
    expect(getErrorMessage(41193, 501, "mcp tool execution is not enabled yet"))
      .toContain("未开放 MCP");

    // Controls: the 400 halves stayed put, at 400 — and the four new codes do not
    // steal the sentences those halves already own.
    expect(getErrorMessage(40098, 400, "comment must be at most 512 characters"))
      .not.toBe(getErrorMessage(41192, 409, "comment must be at most 512 characters"));
    expect(getErrorMessage(40132, 400, "percentage_diff denominator must not be zero"))
      .not.toBe(getErrorMessage(41193, 501, "percentage_diff denominator must not be zero"));
  });

  test("keeps 40085 for the role sentence only", () => {
    expect(getErrorMessage(40085, 400, "role cannot be its own parent"))
      .toBe("角色不能是自身的父角色");
    expect(getErrorMessage(40085, 400, "")).toBe("角色不能是自身的父角色");
  });

  test("renders the app form in the operator's words", () => {
    expect(getErrorMessage(41104, 400, "scenario template does not support agent applications"))
      .toBe("该场景模板不支持 智能体 形态");
    expect(getErrorMessage(41104, 400, "scenario template does not support chat assistants"))
      .toBe("该场景模板不支持对话助手");
  });

  test("keeps 404 detail for non-dataset entities", () => {
    expect(getErrorMessage(404, 404, "chat not found")).toBe("对话助手不存在");
    expect(getErrorMessage(404, 404, "agent not found")).toBe("智能体不存在");
    expect(getErrorMessage(404, 404, "tenant not found")).toBe("工作区不存在");
    expect(getErrorMessage(404, 404, "tool registry entry not found")).toBe("tool registry entry not found");
  });

  // Every agent-scoped route answers this same sentence for a row whose canvas the
  // engine no longer has (internal/service/agent.go agentCanvasGoneMessage). The
  // versions and sessions panels have no panel of their own for it, so the toast is
  // the only place the operator can read it.
  test("names a canvas the engine no longer has in the operator's words", () => {
    expect(getErrorMessage(404, 404, "agent canvas is gone from the engine: this row is a local leftover"))
      .toBe("引擎里已经没有这个画布：这一行是本地残留，请删除该智能体");
  });

  // The generic buckets stay out of the code table on purpose: their detail
  // names the field, and a canned sentence would throw that away.
  test("surfaces the field name for generic parameter buckets", () => {
    expect(getErrorMessage(40060, 400, "question is required")).toBe("缺少必填参数：question");
    expect(getErrorMessage(40000, 400, "ids is required")).toBe("缺少必填参数：ids");
    expect(getErrorMessage(40000, 400, "document_ids is required")).toBe("缺少必填参数：document_ids");
    expect(getErrorMessage(40000, 400, "invalid dataset payload")).toBe("请求体参数无效或缺少必填字段");
    expect(getErrorMessage(40000, 400, "file is required")).toBe("请选择文件");
    expect(getErrorMessage(40000, 400, "file too large (max 20MB)")).toBe("文件过大（上限 20MB）");
    expect(getErrorMessage(40000, 400, "cross-tenant writes require an approval policy"))
      .toBe("cross-tenant writes require an approval policy");
    expect(getErrorMessage(40000, 400, "")).toBe("请求参数无效");
  });

  test("does not globally reinterpret the overloaded setup password code", () => {
    expect(getErrorMessage(40002, 400, "invalid status")).toBe("invalid status");
  });

  test("falls back to the original backend message otherwise", () => {
    expect(getErrorMessage(0, 0, "network down")).toContain("请求超时");
    expect(getErrorMessage(70000, 200, "custom english")).toBe("custom english");
  });
});

describe("getSetupErrorMessage", () => {
  test("prefers setup-specific validation mappings", () => {
    expect(getSetupErrorMessage(40001, "username")).toBe("用户名至少需要 3 个字符");
    expect(getSetupErrorMessage(40002, "password")).toBe("密码至少需要 8 个字符");
  });

  test("preserves detailed setup and configuration backend errors", () => {
    expect(getSetupErrorMessage(40004, "migrate database: migration 71 failed")).toBe(
      "migrate database: migration 71 failed",
    );
    expect(getSetupErrorMessage(40005, "runtime database privilege check failed")).toBe(
      "runtime database privilege check failed",
    );
  });
});

describe("getLoginErrorMessage", () => {
  test("uses the login-specific mapping when a code matches", () => {
    expect(getLoginErrorMessage(40101, 401, "invalid credentials")).toBe("用户名或密码错误");
    expect(getLoginErrorMessage(429, 429, "rate limited")).toBe("登录尝试过于频繁，请等待限流窗口结束后再试");
  });

  test("falls back to the HTTP status message when code is unknown", () => {
    expect(getLoginErrorMessage(12345, 400, "invalid request")).toBe("登录请求无效，请检查用户名和密码");
  });

  test("falls back to the original backend message for unrecognized login errors", () => {
    expect(getLoginErrorMessage(12345, 403, "login denied")).toBe("login denied");
  });
});

// doc/develop/364 §2/§3: the two publish-engine refusals are the only place a user
// learns that a publish was *held* rather than lost. `50331` says the engine never
// confirmed the target is on (so a retry is not the next action), `50330` says the
// revision did publish but the re-enable did not land. Both are 502 and both would
// otherwise surface as the backend's English sentence — the code map is the reader.
describe("publish-engine refusals", () => {
  test("both engine phases speak Chinese instead of the raw 502 detail", () => {
    expect(getErrorMessage(50331, 502, "enabling the target document failed")).toBe(
      "引擎未确认目标文档已启用，发布已暂停；系统会自行核对，请勿重复提交发布",
    );
    expect(getErrorMessage(50330, 502, "re-enable restored document failed")).toBe(
      "恢复成功，但引擎未接受重新启用该文档；请检查文档状态后再决定是否重试",
    );
  });

  // doc/develop/366 §5: the two manual-release refusals. They are one word apart in the
  // backend ("not waiting for you" vs "the engine does not support your claim") and the
  // next action differs, so the client must be able to tell them apart without parsing
  // the English detail.
  // doc/411 M1 / N-02: the two rollback refusals. Both are 409s and both mean "this
  // revision cannot go back online", but the operator's next move differs — re-confirm the
  // citation count on the same dialog, or leave for the removed-sources panel — so one
  // sentence for both would send half of them to a screen that cannot help.
  test("the two rollback refusals point at different surfaces", () => {
    expect(getErrorMessage(41201, 409, "revision 2 is still cited by 3 saved answers")).toContain("引用");
    expect(getErrorMessage(41202, 409, "this revision's source was removed by a scan")).toContain("已移除源");
    expect(getErrorMessage(41201, 409, "x")).not.toBe(getErrorMessage(41202, 409, "x"));
  });

  test("the DataScope refusals point at the governance next step", () => {
    expect(getErrorMessage(41301, 403, "x")).toContain("激活");
    expect(getErrorMessage(41303, 409, "x")).toContain("重新申请");
    expect(getErrorMessage(41304, 409, "x")).not.toBe(getErrorMessage(41303, 409, "x"));
    expect(getErrorMessage(41312, 403, "x")).toContain("透传");
    expect(getErrorMessage(41315, 403, "x")).toContain("授权解释");
    expect(getErrorMessage(41316, 403, "x")).toContain("数据范围策略");
  });

  test("the attachment-ticket refusals name the transient-lifecycle remedy", () => {
    expect(getErrorMessage(41404, 400, "unsupported_type")).toContain("仅支持");
    expect(getErrorMessage(41409, 403, "x")).toContain("暂不允许使用临时附件");
    expect(getErrorMessage(41413, 400, "x")).toContain("Idempotency-Key");
    expect(getErrorMessage(41415, 400, "x")).toContain("extraction_digest");
    expect(getErrorMessage(41421, 409, "x")).not.toBe(getErrorMessage(41427, 409, "x"));
    expect(getErrorMessage(41422, 403, "x")).toContain("快照已过期");
    expect(getErrorMessage(41426, 409, "x")).toContain("租约");
    expect(getErrorMessage(41430, 503, "x")).toContain("补偿通道");
  });

  test("every attachment-band code has its pinned Chinese sentence", () => {
    const pinned: Array<[number, string]> = [
      [41401, "上传的临时附件缺少文件名"],
      [41402, "临时附件内容为空，无法上传"],
      [41403, "临时附件超过 20MB 上限，不支持更大文件；请拆分或改用知识库导入"],
      [41404, "该文件类型不支持作为临时附件，仅支持 txt、md、csv、json、log、html、htm、docx"],
      [41405, "临时附件无法提取文本，请检查文件是否损坏或换用纯文本格式"],
      [41406, "临时附件中没有可提取的文本内容"],
      [41407, "上传对话附件必须指定 chat_id"],
      [41408, "上传智能体附件必须指定 agent_id"],
      [41409, "当前上下文包含受限或机密知识库，暂不允许使用临时附件"],
      [41410, "附件票据无效、重复或已不可用于本次发送，请重新上传"],
      [41411, "附件用途无效，只能是 chat_attachment 或 agent_attachment"],
      [41412, "请求头与请求体的智能体运行标识不一致，请使用同一次运行的标识"],
      [41413, "携带附件的发送请求必须提供 Idempotency-Key 幂等键"],
      [41414, "Idempotency-Key 必须是不超过 128 个字符的可打印 ASCII 字符串"],
      [41415, "附件只完成部分提取，必须显式确认提取范围并回传票据中的 extraction_digest"],
      [41416, "回传的 extraction_digest 与已上传文件的权威提取摘要不一致"],
      [41417, "请求中的附件缺少上传票据 upload_ticket，请重新上传后再发送"],
      [41421, "该 Idempotency-Key 已被不同请求使用；幂等键只能重放原始请求"],
      [41422, "该附件请求的结果快照已过期，不能重放；请重新上传并发送"],
      [41423, "附件结果快照与原始请求不一致或已损坏，拒绝重放"],
      [41424, "该附件票据已被其他请求消费，不能再次使用；请重新上传"],
      [41425, "同一附件请求正在处理中，请等待当前请求完成后再重试"],
      [41426, "当前请求已失去附件消费租约，结果未写入；请重新发送"],
      [41427, "该附件请求此前已失败，不能重放；请重新上传生成新票据并使用新的请求键"],
      [41430, "附件孤儿补偿通道不可用，已拒绝上传以避免产生无法清理的临时文件"],
      [41431, "附件票据签名失败，未返回可用票据；请稍后重试"],
      [41432, "附件票据写入失败，已进入孤儿补偿流程；请稍后重新上传"],
    ];
    for (const [code, sentence] of pinned) {
      expect(getErrorMessage(code, 400, "x")).toBe(sentence);
    }
  });

  test("the two release refusals say what to do next", () => {
    expect(getErrorMessage(41196, 409, "this publish attempt is not waiting for a release"))
      .toContain("决策端点");
    expect(getErrorMessage(41197, 409, "the engine does not hold this revision: x"))
      .toContain("启用位");
    expect(getErrorMessage(41196, 409, "x")).not.toBe(getErrorMessage(41197, 409, "x"));
  });

  // B-2 (doc/371 §2): the deletion-closure codes were raw literals in the service — the server
  // wrote numbers the client's table had never heard of, so the operator read RAGFlow-X's English
  // in a Chinese console. Three codes, three sentences, and the two restore refusals must not
  // collapse into one: 41174's remedy is a re-scan, 41176's is "this row was never eligible".
  test("the deletion-closure refusals say which remedy is left", () => {
    expect(getErrorMessage(41174, 409, "the observation window for this removed source has closed")).toContain(
      "重新扫描",
    );
    expect(getErrorMessage(41176, 409, "only a removed source can be restored")).toContain("不适用");
    expect(getErrorMessage(41174, 409, "x")).not.toBe(getErrorMessage(41176, 409, "x"));
    // 41173 is not a restore refusal at all: it is the scanner refusing a mass removal, and its
    // sentence has to name the threshold the operator just crossed.
    expect(getErrorMessage(41173, 409, "too many sources would be removed at once")).toContain("20%");
  });

  test("a neighbouring 502 keeps its own sentence", () => {
    // The guard against a copy-paste that points two codes at one sentence: 50259 is a
    // write-lock failure and must not inherit the publish wording.
    expect(getErrorMessage(50259, 502, "write lock failed")).toBe("写锁执行失败，请稍后重试");
  });
});
