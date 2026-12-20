package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// BuiltinScenarioTemplate is the single content source for the shipped
// scenario templates (doc/228 §3.1 T7.0). The web wizard reads the same rows
// through the catalog API; there is no static frontend copy anymore.
//
// The payload is an authored v3 pack (doc/276 §6.4): one document carries the
// business copy, the application prompt and parameters, the evaluation fixture
// and — for templates that offer the agent form — the agent canvas. The forms the
// template offers are the pack's `application.appTypes`, so nothing is declared
// twice.
type BuiltinScenarioTemplate struct {
	Key         string
	Name        string
	Description string
	Payload     ScenarioTemplatePayload
}

// Forms are the app types this template can be instantiated as.
func (t BuiltinScenarioTemplate) Forms() []string {
	if t.Payload.Pack == nil {
		return nil
	}
	return t.Payload.Pack.Application.Forms()
}

// builtinScenarioBootstrapActor is the audit actor recorded for system-seeded
// templates. Tenant users never authenticate as this principal.
const builtinScenarioBootstrapActor = "system"

// Builtin capability requirements (doc/276 §7.2.1). Each shipped template
// declares the parse intent of its primary dataset and the capabilities the
// scenario needs, so "A 阶段做完还是 naive" cannot happen: the wizard creates the
// dataset from this intent instead of the hardcoded upstream default.
var (
	requireVectorOperational = ScenarioCapabilityRequirement{Capability: CapabilityVector, Scope: scenarioRequirementScopeAll, MinLevel: scenarioRequirementLevelOperation}
	requireMetadataReady     = ScenarioCapabilityRequirement{Capability: CapabilityMetadataFilter, Scope: scenarioRequirementScopeAll, MinLevel: scenarioRequirementLevelReady}
	requireCitationConfig    = ScenarioCapabilityRequirement{Capability: CapabilityCitationLocator, Scope: scenarioRequirementScopePrimary, MinLevel: scenarioRequirementLevelConfig}
)

// builtinKnowledge builds the knowledge block for one shipped template.
func builtinKnowledge(chunkMethod string, required ...ScenarioCapabilityRequirement) *ScenarioTemplateKnowledge {
	return &ScenarioTemplateKnowledge{
		Aggregate: scenarioAggregateAllRequired,
		Datasets: []ScenarioKnowledgeDataset{{
			Role: scenarioDatasetRolePrimary,
			ParseIntent: &ScenarioParseIntent{
				Mode:        model.ParseModeBuiltin,
				ChunkMethod: chunkMethod,
			},
		}},
		RequiredCapabilities: required,
	}
}

// builtinScenarioKnowledge is builtinKnowledge plus the dataset roles the wizard
// suggests for the scenario. The suggestions belong on the dataset (v3), which is
// what the v2 `datasetSuggestions` projection and the chat instantiation path read.
func builtinScenarioKnowledge(chunkMethod string, suggestions []string, required ...ScenarioCapabilityRequirement) *ScenarioTemplateKnowledge {
	knowledge := builtinKnowledge(chunkMethod, required...)
	knowledge.Datasets[0].Suggestions = suggestions
	return knowledge
}

// builtinScenarioPrompt lifts the shipped prompt preset into a pack prompt. The
// preset table stays the authoring source for the shipped voice; a pack carries
// the resolved text inline so an export stands alone (doc/276 §6.4: v3 inlines
// what v2 referenced by preset id).
func builtinScenarioPrompt(key string) ScenarioPackPrompt {
	preset, ok := scenarioPromptPresets[key]
	if !ok {
		return ScenarioPackPrompt{}
	}
	return ScenarioPackPrompt{System: preset.system, Prologue: preset.prologue, EmptyResponse: preset.emptyResponse}
}

// builtinScenarioParameters lifts the named parameter profile into pack knobs, so
// a shipped template keeps the retrieval behaviour it had as a v2 payload.
func builtinScenarioParameters(profileID string) ScenarioPackParameters {
	profile, ok := scenarioParameterProfiles[profileID]
	if !ok {
		return ScenarioPackParameters{}
	}
	llmSetting := make(map[string]interface{}, len(profile.llmSetting))
	for key, value := range profile.llmSetting {
		llmSetting[key] = value
	}
	return ScenarioPackParameters{
		TopN:                   profile.topN,
		SimilarityThreshold:    profile.similarityThreshold,
		VectorSimilarityWeight: profile.vectorWeight,
		LLMSetting:             llmSetting,
	}
}

// builtinScenarioQuestions turns plain evaluation questions into pack fixtures.
// The shipped templates check the answer, not keyword recall, so they carry no
// per-question expectations yet.
func builtinScenarioQuestions(questions ...string) []ScenarioPackEvalQuestion {
	out := make([]ScenarioPackEvalQuestion, 0, len(questions))
	for _, question := range questions {
		out = append(out, ScenarioPackEvalQuestion{Question: question})
	}
	return out
}

// builtinScenarioPayload assembles the stored payload for one shipped pack: the
// pack itself plus the v2 projection every legacy reader consumes, so in-process
// callers (catalog lookups, tests) see the same fields the database decode
// produces.
func builtinScenarioPayload(pack *ScenarioPack) ScenarioTemplatePayload {
	return pack.ProjectPayload()
}

// builtinScenarioAgent offers the agent form: a canvas only ships inside a pack,
// and the canvas file is authored next to this catalog (scenario_canvas/).
func builtinScenarioAgent(key string) ScenarioPackRuntimeExtension {
	return ScenarioPackRuntimeExtension{RAGFlow: &ScenarioPackRAGFlowExtension{CanvasDSL: builtinScenarioCanvas(key)}}
}

var builtinScenarioTemplates = []BuiltinScenarioTemplate{
	{
		Key:         "enterprise-qa",
		Name:        "企业知识问答",
		Description: "员工日常问题统一入口，先给结论、再给依据。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "企业知识问答助手",
				ExpectedOutcome:  "高频业务问题优先解决，引用率和采纳率可见。",
				PermissionAdvice: "全员可访问；管理配置仅限实施管理员。",
				SampleQuestions:  []string{"报销流程是什么？", "新员工第 1 周要完成什么？"},
				PublishChecklist: []string{"绑定最新制度库", "试跑 10 个高频问题", "开启反馈"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Enterprise knowledge Q&A",
						Description:        "One entry point for everyday employee questions: conclusion first, evidence after.",
						DatasetSuggestions: []string{"Policies", "FAQ", "Project knowledge"},
						SampleQuestions:    []string{"What is the expense reimbursement process?", "What must a new hire complete in week 1?"},
						EvaluationQuestions: []string{
							"What are the reimbursement limits and cut-off times?",
							"Which approvers does the reimbursement flow require?",
						},
						PermissionAdvice: "Available to everyone; configuration is limited to implementation admins.",
						PublishChecklist: []string{"Bind the current policy set", "Trial-run 10 frequent questions", "Enable feedback"},
						ExpectedOutcome:  "Frequent questions resolve first, with visible citation and adoption rates.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"制度流程", "FAQ", "项目知识包"}, requireVectorOperational),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("enterprise-qa"),
				Parameters:    builtinScenarioParameters("balanced"),
				ProfileSource: "balanced",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"报销标准和截止时间是什么？",
				"报销流程需要哪些审批人？",
			)},
			RuntimeExtension: builtinScenarioAgent("enterprise-qa"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "policy",
		Name:        "制度与员工助手",
		Description: "人事、行政、考勤、报销等制度口径统一。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "制度与员工事务问答助手",
				ExpectedOutcome:  "制度问题不再依赖人工反复解释。",
				PermissionAdvice: "全员可访问；工资类制度按团队权限单独隔离。",
				SampleQuestions:  []string{"年假如何申请？", "加班调休的有效期是多久？"},
				PublishChecklist: []string{"确认制度版本生效时间", "标记敏感薪资文档", "开启引用展示"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Policy and employee assistant",
						Description:        "One consistent answer for HR, admin, attendance and expense policies.",
						DatasetSuggestions: []string{"Employee handbook", "Policy documents", "Policy FAQ"},
						SampleQuestions:    []string{"How do I request annual leave?", "How long does overtime time-off stay valid?"},
						EvaluationQuestions: []string{
							"What are the probation review criteria?",
							"Who approves a leave request?",
						},
						PermissionAdvice: "Available to everyone; salary-related policies are isolated per team.",
						PublishChecklist: []string{"Confirm the effective policy version", "Mark sensitive salary documents", "Show citations"},
						ExpectedOutcome:  "Policy questions stop depending on repeated manual explanation.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"员工手册", "制度文件", "政策问答"}, requireVectorOperational, requireCitationConfig),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("policy"),
				Parameters:    builtinScenarioParameters("safe"),
				ProfileSource: "safe",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"试用期考核标准是什么？",
				"请假审批链路是谁？",
			)},
			RuntimeExtension: builtinScenarioAgent("policy"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "customer-service",
		Name:        "客服 FAQ",
		Description: "客服可复制回复、口径统一、复杂问题转人工。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "一线客服问答助手",
				ExpectedOutcome:  "一线客服回复速度和口径一致性提升。",
				PermissionAdvice: "客服团队可访问；管理配置仅限服务负责人。",
				SampleQuestions:  []string{"订单未收到怎么办？", "发票丢失如何补开？"},
				PublishChecklist: []string{"绑定 FAQ 和政策", "验证无答案转人工", "统计采纳率"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Customer service FAQ",
						Description:        "Copy-ready replies, one service voice, and escalation for complex cases.",
						DatasetSuggestions: []string{"Support FAQ", "Ticket cases", "Service policies"},
						SampleQuestions:    []string{"What if the order never arrived?", "How do I reissue a lost invoice?"},
						EvaluationQuestions: []string{
							"What are the conditions for a 7-day no-reason return?",
							"Who owns an escalated complaint?",
						},
						PermissionAdvice: "Available to the support team; configuration is limited to the service owner.",
						PublishChecklist: []string{"Bind FAQ and policies", "Verify the hand-off path when no answer exists", "Track adoption"},
						ExpectedOutcome:  "Faster first-line replies with a consistent service voice.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("general", []string{"客服 FAQ", "工单案例", "服务政策"}, requireVectorOperational),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("customer-service"),
				Parameters:    builtinScenarioParameters("balanced"),
				ProfileSource: "balanced",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"7 天无理由退货条件是什么？",
				"投诉升级给哪个负责人？",
			)},
			RuntimeExtension: builtinScenarioAgent("customer-service"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "product-manual",
		Name:        "产品与设备手册",
		Description: "按型号检索操作、故障、维护和配件信息。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "产品与设备手册检索助手",
				ExpectedOutcome:  "现场工程师减少翻手册时间并降低误操作。",
				PermissionAdvice: "技术支持、售后和现场工程师可访问。",
				SampleQuestions:  []string{"设备报 E03 如何处理？", "泵体滤芯多久更换？"},
				PublishChecklist: []string{"确认型号目录", "验证故障码检索", "补充安全警告"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Product and equipment manual",
						Description:        "Look up operation, fault, maintenance and spare-part details by model.",
						DatasetSuggestions: []string{"Product manuals", "Service manuals", "Spare parts"},
						SampleQuestions:    []string{"How do I handle error E03?", "How often should the pump filter be replaced?"},
						EvaluationQuestions: []string{
							"What is the official E03 resolution procedure?",
							"Which safety steps apply when replacing the filter?",
						},
						PermissionAdvice: "Available to technical support, after-sales and field engineers.",
						PublishChecklist: []string{"Confirm the model catalog", "Verify fault-code retrieval", "Add safety warnings"},
						ExpectedOutcome:  "Field engineers spend less time in manuals and make fewer mistakes.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"产品手册", "维修手册", "配件清单"}, requireVectorOperational, requireMetadataReady),
			Application: ScenarioPackApplication{
				AppType:       "search",
				AppTypes:      []string{"search", "agent"},
				Prompt:        builtinScenarioPrompt("product-manual"),
				Parameters:    builtinScenarioParameters("safe"),
				ProfileSource: "safe",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"E03 的官方处理步骤是什么？",
				"更换滤芯需要注意哪些安全项？",
			)},
			RuntimeExtension: builtinScenarioAgent("product-manual"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "sales-support",
		Name:        "销售支持",
		Description: "统一产品卖点、案例、报价边界和异议处理。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "销售准备与口径助手",
				ExpectedOutcome:  "销售准备时间和口径风险下降。",
				PermissionAdvice: "销售团队可访问；成本和底价文档单独授权。",
				SampleQuestions:  []string{"向制造业客户推荐哪个方案？", "常见异议如何回应？"},
				PublishChecklist: []string{"隔离成本底价", "绑定最新案例", "检查承诺边界"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Sales support",
						Description:        "Aligned value propositions, references, pricing boundaries and objection handling.",
						DatasetSuggestions: []string{"Product material", "Customer stories", "Sales playbooks"},
						SampleQuestions:    []string{"Which offering fits a manufacturing customer?", "How should I answer the common objection?"},
						EvaluationQuestions: []string{
							"What are the three core value points?",
							"Which discounts require approval?",
						},
						PermissionAdvice: "Available to sales; cost and floor-price documents need separate grants.",
						PublishChecklist: []string{"Isolate cost and floor price", "Bind the latest references", "Check commitment boundaries"},
						ExpectedOutcome:  "Less preparation time and lower messaging risk.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("general", []string{"产品资料", "客户案例", "销售话术"}, requireVectorOperational),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "agent"},
				Prompt:        builtinScenarioPrompt("sales-support"),
				Parameters:    builtinScenarioParameters("balanced"),
				ProfileSource: "balanced",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"产品的三个核心卖点是什么？",
				"哪些折扣需要审批？",
			)},
			RuntimeExtension: builtinScenarioAgent("sales-support"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "contract-compliance",
		Name:        "合同与合规",
		Description: "条款要点、风险提示、审批依据可追溯。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "合同条款与合规审阅助手",
				ExpectedOutcome:  "合同初审更快且每个结论可回溯。",
				PermissionAdvice: "法务、合规和授权商务可访问；终稿修改仍走审批。",
				SampleQuestions:  []string{"付款条款有哪些风险？", "数据保护条款怎么审？"},
				PublishChecklist: []string{"开启无引用不回答", "绑定审批口径", "定期复查模板"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Contract and compliance",
						Description:        "Clause summaries, risk flags and approval evidence that can be traced back.",
						DatasetSuggestions: []string{"Contract templates", "Compliance policies", "Approval rules"},
						SampleQuestions:    []string{"What are the risks in the payment clause?", "How should the data protection clause be reviewed?"},
						EvaluationQuestions: []string{
							"Where does the penalty cap come from in the source text?",
							"Which approvals does cross-border data transfer require?",
						},
						PermissionAdvice: "Available to legal, compliance and authorized business staff; final edits still need approval.",
						PublishChecklist: []string{"Require citations before answering", "Bind approval rules", "Review templates regularly"},
						ExpectedOutcome:  "Faster first-pass contract review with traceable conclusions.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("paper", []string{"合同模板", "合规制度", "审批口径"}, requireVectorOperational, requireCitationConfig, requireMetadataReady),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "agent"},
				Prompt:        builtinScenarioPrompt("contract-compliance"),
				Parameters:    builtinScenarioParameters("citation-strict"),
				ProfileSource: "citation-strict",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"违约金上限的原文依据是什么？",
				"数据出境需要哪些审批？",
			)},
			RuntimeExtension: builtinScenarioAgent("contract-compliance"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "operations",
		Name:        "IT 与运维助手",
		Description: "故障排查、变更步骤、回退方案和负责人可查。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "IT 运维排障助手",
				ExpectedOutcome:  "故障处理路径更稳定，避免临时猜测命令。",
				PermissionAdvice: "运维和技术负责人可访问；生产变更保持审批门禁。",
				SampleQuestions:  []string{"生产队列积压怎么排查？", "数据库回退步骤是什么？"},
				PublishChecklist: []string{"绑定最新变更 SOP", "验证危险命令提示", "开启审计"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "IT and operations assistant",
						Description:        "Troubleshooting, change steps, rollback plans and owners in one place.",
						DatasetSuggestions: []string{"Runbooks", "Change records", "Postmortems"},
						SampleQuestions:    []string{"How do I triage a production queue backlog?", "What is the database rollback procedure?"},
						EvaluationQuestions: []string{
							"What is the first response when a service stops responding?",
							"Who confirms a release rollback?",
						},
						PermissionAdvice: "Available to operations and technical leads; production changes stay behind approvals.",
						PublishChecklist: []string{"Bind the latest change SOP", "Verify dangerous-command warnings", "Enable audit"},
						ExpectedOutcome:  "More stable incident handling without improvised commands.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"运维手册", "变更记录", "故障复盘"}, requireVectorOperational),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("operations"),
				Parameters:    builtinScenarioParameters("safe"),
				ProfileSource: "safe",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"服务无响应的第一处理动作是什么？",
				"发布回退由谁确认？",
			)},
			RuntimeExtension: builtinScenarioAgent("operations"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "training",
		Name:        "培训与 Onboarding",
		Description: "按角色生成学习路径、练习和验收标准。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "培训与入职学习路径助手",
				ExpectedOutcome:  "新员工上手周期可衡量并缩短。",
				PermissionAdvice: "全员可访问；部门专属材料按团队授权。",
				SampleQuestions:  []string{"新销售第 1 周学什么？", "实施工程师需要掌握哪些流程？"},
				PublishChecklist: []string{"按角色分层材料", "验证学习路径", "收集反馈"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Training and onboarding",
						Description:        "Role-based learning paths, exercises and acceptance criteria.",
						DatasetSuggestions: []string{"Role onboarding kits", "Process guides", "Assessment material"},
						SampleQuestions:    []string{"What does a new sales rep learn in week 1?", "Which processes must implementation engineers know?"},
						EvaluationQuestions: []string{
							"What are the key acceptance items for month 1?",
							"Which system trainings must a new hire attend?",
						},
						PermissionAdvice: "Available to everyone; department-specific material follows team grants.",
						PublishChecklist: []string{"Layer material by role", "Verify the learning path", "Collect feedback"},
						ExpectedOutcome:  "Time to productivity becomes measurable and shorter.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"岗位培训包", "流程说明", "考核材料"}, requireVectorOperational),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "agent"},
				Prompt:        builtinScenarioPrompt("training"),
				Parameters:    builtinScenarioParameters("balanced"),
				ProfileSource: "balanced",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"第 1 个月的关键验收项是什么？",
				"新员工需要参加哪些系统培训？",
			)},
			RuntimeExtension: builtinScenarioAgent("training"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "finance",
		Name:        "财务与报表",
		Description: "指标口径、数据来源、审批和截止时间可追溯。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "财务口径与报表助手",
				ExpectedOutcome:  "报表口径争议减少，管理分析更快。",
				PermissionAdvice: "财务和管理者可访问；明细数据仍按项目/团队隔离。",
				SampleQuestions:  []string{"毛利率如何计算？", "月结截止日是哪天？"},
				PublishChecklist: []string{"锁定指标版本", "验证口径引用", "限制敏感明细"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Finance and reporting",
						Description:        "Metric definitions, data sources, approvals and cut-off dates that can be traced.",
						DatasetSuggestions: []string{"Finance policies", "Metric definitions", "Report guides"},
						SampleQuestions:    []string{"How is gross margin calculated?", "When is the month-end close deadline?"},
						EvaluationQuestions: []string{
							"What is the definition of DSO?",
							"What is the review chain for expense payments?",
						},
						PermissionAdvice: "Available to finance and managers; detailed records stay isolated per project/team.",
						PublishChecklist: []string{"Pin the metric version", "Verify definition citations", "Restrict sensitive detail"},
						ExpectedOutcome:  "Fewer definition disputes and faster management analysis.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"财务制度", "指标口径", "报表说明"}, requireVectorOperational, requireMetadataReady),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("finance"),
				Parameters:    builtinScenarioParameters("safe"),
				ProfileSource: "safe",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"应收周转天数的口径是什么？",
				"报销付款审核链路是什么？",
			)},
			RuntimeExtension: builtinScenarioAgent("finance"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},

	{
		Key:         "policy-compliance",
		Name:        "制度合规问答",
		Description: "制度条款、适用范围、审批权限与留痕要求统一口径，必须给出条款依据。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "制度合规问答助手",
				ExpectedOutcome:  "制度合规问题可追溯依据，减少口头解释和越权承诺。",
				PermissionAdvice: "全员可访问；合规、审计和敏感制度文档按团队权限隔离。",
				SampleQuestions:  []string{"采购合同需要哪一级审批？", "制度未覆盖的场景如何处理？"},
				PublishChecklist: []string{"确认现行制度版本与生效日期", "核对条款引用定位", "复核敏感制度权限"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Policy compliance Q&A",
						Description:        "Consistent answers on policy clauses, applicability, approval authority and audit evidence, always with clause citations.",
						DatasetSuggestions: []string{"Policy documents", "Compliance manual", "Approval matrix"},
						SampleQuestions:    []string{"Which approval level does a procurement contract require?", "How should a scenario not covered by policy be handled?"},
						EvaluationQuestions: []string{
							"Which approval authority applies to procurement contracts?",
							"What evidence must be retained for a policy exception?",
						},
						PermissionAdvice: "Available to everyone; restricted policies are isolated per team.",
						PublishChecklist: []string{"Confirm the effective policy version and date", "Verify clause citation anchors", "Review restricted policy access"},
						ExpectedOutcome:  "Policy answers carry traceable clauses and reduce verbal or overreaching commitments.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"制度文件", "合规手册", "审批权限表"}, requireVectorOperational, requireCitationConfig),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("policy-compliance"),
				Parameters:    builtinScenarioParameters("citation-strict"),
				ProfileSource: "citation-strict",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"采购合同需要哪一级审批？",
				"制度未覆盖的场景应如何处理？",
			)},
			Governance: &ScenarioPackGovernance{
				Sensitivity:        model.SensitivityInternal,
				BusinessDomain:     "制度合规",
				ReviewIntervalDays: 180,
				ValidityDays:       365,
			},
			RuntimeExtension: builtinScenarioAgent("policy-compliance"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},
	{
		Key:         "quality-system",
		Name:        "质量体系与作业指导文件",
		Description: "质量程序、作业步骤、检验标准与异常处理，按受控文件编号引用。",
		Payload: builtinScenarioPayload(&ScenarioPack{
			Schema: ScenarioPackSchemaV3,
			Business: ScenarioPackBusiness{
				Role:             "质量体系与作业指导文件助手",
				ExpectedOutcome:  "一线和质量人员按现行受控文件执行，减少误用旧版作业指导书。",
				PermissionAdvice: "质量、生产和技术人员可访问；受控文件发布须走审批与换版。",
				SampleQuestions:  []string{"首件检验需要记录哪些项目？", "出现批量不合格按哪份程序处理？"},
				PublishChecklist: []string{"确认受控文件编号与版本", "核对检验标准与记录表单", "配置异常升级流程"},
				Translations: map[string]ScenarioTemplateTranslation{
					"en": {
						Name:               "Quality system and work instructions",
						Description:        "Quality procedures, work steps, inspection criteria and nonconformance handling, cited by controlled document number.",
						DatasetSuggestions: []string{"Quality manual", "Work instructions", "Inspection standards"},
						SampleQuestions:    []string{"Which items must a first-article inspection record?", "Which procedure applies to a batch nonconformance?"},
						EvaluationQuestions: []string{
							"What are the required first-article inspection records?",
							"Which procedure governs batch nonconformance handling?",
						},
						PermissionAdvice: "Available to quality, production and engineering staff; controlled documents publish through version approval.",
						PublishChecklist: []string{"Confirm controlled document numbers and versions", "Verify inspection criteria and record forms", "Configure nonconformance escalation"},
						ExpectedOutcome:  "Frontline and quality staff follow current controlled documents and avoid superseded work instructions.",
					},
				},
			},
			Knowledge: builtinScenarioKnowledge("book", []string{"质量手册", "作业指导书", "检验标准"}, requireVectorOperational, requireMetadataReady),
			Application: ScenarioPackApplication{
				AppType:       "chat",
				AppTypes:      []string{"chat", "search", "agent"},
				Prompt:        builtinScenarioPrompt("quality-system"),
				Parameters:    builtinScenarioParameters("safe"),
				ProfileSource: "safe",
			},
			Eval: ScenarioPackEval{Questions: builtinScenarioQuestions(
				"首件检验需要记录哪些项目？",
				"批量不合格按哪份程序处理？",
			)},
			Governance: &ScenarioPackGovernance{
				Sensitivity:        model.SensitivityInternal,
				BusinessDomain:     "质量体系",
				ReviewIntervalDays: 90,
				ValidityDays:       365,
			},
			RuntimeExtension: builtinScenarioAgent("quality-system"),
			Requires:         ScenarioPackRequires{PackSchema: "v3"},
		}),
	},}

// BuiltinScenarioTemplates returns a defensive copy of the shipped catalog.
func BuiltinScenarioTemplates() []BuiltinScenarioTemplate {
	out := make([]BuiltinScenarioTemplate, 0, len(builtinScenarioTemplates))
	for _, item := range builtinScenarioTemplates {
		copied := item
		copied.Payload = builtinScenarioPayload(copied.Payload.Pack)
		out = append(out, copied)
	}
	return out
}

// EnsureBuiltinScenarioTemplates seeds the shipped templates for one tenant.
//
// doc/276 §7.1 step 1: the shipped catalog is *the platform baseline*, so in
// steady state this is only called with model.PlatformTenantID. The function
// stays tenant-parameterised because bootstrap and tests still address the
// platform tenant explicitly.
//
// Semantics changed with the 2.0 baseline (R23):
//   - a missing key is created (returns 1 in the created count);
//   - a platform `builtin` row whose payload hash differs is *upgraded by
//     appending an immutable version* and bumping latest_version, never by
//     rewriting the existing version;
//   - a workspace row that reuses a builtin key is a fork/customization and is
//     never touched.
func (s *Service) EnsureBuiltinScenarioTemplates(ctx context.Context, tenantID string) (int, error) {
	if tenantID == "" {
		return 0, nil
	}
	existing, _, err := s.Store.ListScenarioTemplates(ctx, tenantID, 1, 500, repository.GovernanceFilter{})
	if err != nil {
		return 0, err
	}
	byKey := make(map[string]model.ScenarioTemplateAsset, len(existing))
	for _, asset := range existing {
		byKey[asset.Key] = asset
	}
	created := 0
	now := time.Now().UTC()
	for _, item := range builtinScenarioTemplates {
		payload, err := json.Marshal(item.Payload)
		if err != nil {
			return created, err
		}
		appTypes, err := validAppTypes(item.Forms())
		if err != nil {
			return created, err
		}
		if asset, ok := byKey[item.Key]; ok {
			// Only the platform baseline may advance in place. A tenant row with
			// the same key belongs to the workspace and must not be rewritten by
			// a later release.
			if tenantID != model.PlatformTenantID || asset.Source != model.TemplateSourceBuiltin {
				continue
			}
			if hashTemplatePayload(asset.PayloadJSON) == hashTemplatePayload(string(payload)) {
				continue
			}
			if _, err := s.UpdateScenarioTemplate(ctx, tenantID, builtinScenarioBootstrapActor, asset.ID, ScenarioTemplateInput{
				Key: item.Key, Name: item.Name, AppTypes: appTypes, Description: item.Description,
				Status: model.AssetStatusPublished, Payload: item.Payload, ChangeNote: "builtin seed upgrade",
			}); err != nil {
				return created, err
			}
			continue
		}
		asset := &model.ScenarioTemplateAsset{
			ID: id.New(), TenantID: tenantID, Key: item.Key, Name: item.Name,
			AppTypes: joinStrings(appTypes, ","), Description: item.Description,
			LatestVersion: 1, Source: model.TemplateSourceBuiltin,
			Status: model.AssetStatusPublished, PayloadJSON: string(payload),
			BaselineKey: item.Key, BaselineVersion: 1, LineageState: model.LineageStateConfirmedBaseline,
			CreatedBy: builtinScenarioBootstrapActor, CreatedAt: now, UpdatedAt: now,
		}
		version := &model.ScenarioTemplateVersion{
			ID: id.New(), TenantID: tenantID, TemplateID: asset.ID, Version: 1,
			PayloadJSON: asset.PayloadJSON, ChangeNote: "builtin seed",
			PayloadSchema:      payloadSchemaOf(item.Payload),
			SnapshotProvenance: model.SnapshotAuthored,
			CreatedBy:          builtinScenarioBootstrapActor, CreatedAt: now,
		}
		if err := s.Store.CreateScenarioTemplate(ctx, asset, version); err != nil {
			// A concurrent bootstrap (or a tenant edit landing first) already
			// created the key: treat it as a no-op instead of failing the seed.
			current, getErr := s.Store.GetScenarioTemplateByKey(ctx, tenantID, item.Key)
			if getErr == nil && current != nil {
				continue
			}
			return created, err
		}
		created++
	}
	return created, nil
}

// BootstrapScenarioTemplates seeds the platform baseline at startup and then
// backfills lineage on existing workspace copies (doc/276 §7.1 steps 1 and 7).
// It is idempotent: re-running it creates no duplicate rows and no duplicate
// versions. Failures are logged and audited but never block startup.
func (s *Service) BootstrapScenarioTemplates(ctx context.Context) {
	created, err := s.EnsureBuiltinScenarioTemplates(ctx, model.PlatformTenantID)
	entry := &model.AuditLog{
		ID: id.New(), TenantID: model.PlatformTenantID, UserID: builtinScenarioBootstrapActor,
		Action: "scenario_template.bootstrap", Resource: "scenario-template",
		Result: "SUCCESS", DetailJSON: fmt.Sprintf(`{"created":%d}`, created), At: time.Now().UTC(),
	}
	if err != nil {
		entry.Result = "FAILED"
		entry.DetailJSON = fmt.Sprintf(`{"created":%d,"error":"bootstrap failed"}`, created)
		logger.Warn("scenario template bootstrap failed", "error", err)
	}
	if auditErr := s.RecordAudit(ctx, entry); auditErr != nil {
		logger.Warn("scenario template bootstrap audit failed", "error", auditErr)
	}
	if err != nil {
		return
	}
	s.BootstrapScenarioTemplateLineage(ctx)
}

func joinStrings(values []string, sep string) string {
	if len(values) == 0 {
		return ""
	}
	out := values[0]
	for _, value := range values[1:] {
		out += sep + value
	}
	return out
}
