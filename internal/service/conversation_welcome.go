package service

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// ConversationWelcomeMode describes one of the three explicit conversation
// entry modes offered before an assistant is chosen.
type ConversationWelcomeMode struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Kinds       []string `json:"kinds"`
}

// ConversationWelcome is the server-authored welcome material for the
// conversation center. Copy is resolved template -> assistant -> defaults.
type ConversationWelcome struct {
	Modes              []ConversationWelcomeMode `json:"modes"`
	Mode               string                    `json:"mode,omitempty"`
	Kind               string                    `json:"kind,omitempty"`
	TargetID           string                    `json:"target_id,omitempty"`
	Welcome            string                    `json:"welcome"`
	SuggestedQuestions []string                  `json:"suggested_questions"`
	Source             string                    `json:"source"`
}

func conversationWelcomeLanguage(lang string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en") {
		return "en"
	}
	return "zh"
}

func conversationWelcomeModes(lang string) []ConversationWelcomeMode {
	if lang == "en" {
		return []ConversationWelcomeMode{
			{ID: "knowledge_qa", Name: "Knowledge Q&A", Description: "Grounded answers with citations from your authorized knowledge bases.", Kinds: []string{"chat"}},
			{ID: "deep_analysis", Name: "Deep Analysis", Description: "Multi-document retrieval and synthesis for research and comparison.", Kinds: []string{"search"}},
			{ID: "tool_task", Name: "Tool Tasks", Description: "Task-oriented assistants that combine tools and knowledge workflows.", Kinds: []string{"agent"}},
		}
	}
	return []ConversationWelcomeMode{
		{ID: "knowledge_qa", Name: "知识问答", Description: "基于已授权知识库给出带引用的可靠回答。", Kinds: []string{"chat"}},
		{ID: "deep_analysis", Name: "深度分析", Description: "跨文档检索与综合分析，适合研究与对比类问题。", Kinds: []string{"search"}},
		{ID: "tool_task", Name: "工具任务", Description: "通过智能体编排工具与知识流程完成具体任务。", Kinds: []string{"agent"}},
	}
}

func conversationWelcomeModeForKind(kind string) string {
	switch kind {
	case "chat":
		return "knowledge_qa"
	case "search":
		return "deep_analysis"
	case "agent":
		return "tool_task"
	default:
		return ""
	}
}

func conversationWelcomeDefaults(lang, kind string) (string, []string) {
	if lang == "en" {
		switch kind {
		case "search":
			return "Describe the topic or question you want analyzed across your knowledge bases.",
				[]string{"Compare the key points across these documents", "Summarize the latest relevant evidence", "What are the risks and open questions?"}
		case "agent":
			return "Tell the agent what task you want to complete.",
				[]string{"Start a guided workflow", "Collect the required information", "Summarize the outcome with sources"}
		default:
			return "Hi! I am your enterprise knowledge assistant. How can I help?",
				[]string{"What are the latest policies?", "Summarize this knowledge base", "Which documents cover this topic?"}
		}
	}
	switch kind {
	case "search":
		return "请描述你想在知识库中深入分析的主题或问题。",
			[]string{"对比这些文档的核心观点", "总结最新的相关证据", "有哪些风险和待确认问题？"}
	case "agent":
		return "请告诉智能体你想完成什么任务。",
			[]string{"启动引导流程", "收集完成任务所需信息", "总结结果并给出依据"}
	default:
		return "你好！我是企业知识助手，请问有什么可以帮您？",
			[]string{"最新的制度要求是什么？", "帮我总结这个知识库", "哪些文档提到了这个主题？"}
	}
}

func cleanWelcomeQuestions(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
		if len(out) == 6 {
			break
		}
	}
	return out
}

func localizedTranslation(translations map[string]ScenarioTemplateTranslation, lang string) (ScenarioTemplateTranslation, bool) {
	if len(translations) == 0 {
		return ScenarioTemplateTranslation{}, false
	}
	candidates := []string{lang}
	if lang == "zh" {
		candidates = append(candidates, "zh-CN", "zh_CN")
	} else if lang == "en" {
		candidates = append(candidates, "en-US", "en_US")
	}
	for _, key := range candidates {
		if tr, ok := translations[key]; ok {
			return tr, true
		}
	}
	return ScenarioTemplateTranslation{}, false
}

func templatePromptTranslation(payload ScenarioTemplatePayload, lang string) string {
	if payload.Pack == nil {
		return ""
	}
	translations := payload.Pack.Application.Prompt.Translations
	if len(translations) == 0 {
		return ""
	}
	if value := strings.TrimSpace(translations[lang]); value != "" {
		return value
	}
	if lang == "zh" {
		if value := strings.TrimSpace(translations["zh-CN"]); value != "" {
			return value
		}
	}
	return ""
}

func assistantWelcomeFromConfig(raw string) (string, []string) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	var doc struct {
		PromptConfig      map[string]interface{} `json:"prompt_config"`
		Prompt            map[string]interface{} `json:"prompt"`
		Prologue          string                 `json:"prologue"`
		Suggested         []string               `json:"suggested_questions"`
		SampleQuestions   []string               `json:"sample_questions"`
		LegacySuggestions []string               `json:"suggestedQuestions"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return "", nil
	}
	prologue := strings.TrimSpace(doc.Prologue)
	questions := append([]string{}, doc.Suggested...)
	questions = append(questions, doc.SampleQuestions...)
	questions = append(questions, doc.LegacySuggestions...)
	if len(doc.Prompt) > 0 {
		if value, ok := doc.Prompt["prologue"].(string); ok && prologue == "" {
			prologue = strings.TrimSpace(value)
		}
	}
	for _, key := range []string{"suggested_questions", "sample_questions", "suggestedQuestions"} {
		if values, ok := doc.PromptConfig[key]; ok {
			switch typed := values.(type) {
			case []interface{}:
				for _, item := range typed {
					if text, ok := item.(string); ok {
						questions = append(questions, text)
					}
				}
			case []string:
				questions = append(questions, typed...)
			}
		}
		if values, ok := doc.Prompt[key]; ok {
			switch typed := values.(type) {
			case []interface{}:
				for _, item := range typed {
					if text, ok := item.(string); ok {
						questions = append(questions, text)
					}
				}
			case []string:
				questions = append(questions, typed...)
			}
		}
	}
	if value, ok := doc.PromptConfig["prologue"].(string); ok && prologue == "" {
		prologue = strings.TrimSpace(value)
	}
	return prologue, cleanWelcomeQuestions(questions)
}

func currentTenantScope(tenantID string) TenantScope {
	return TenantScope{
		Kind:             TenantScopeCurrent,
		ActorTenantID:    tenantID,
		TargetTenantID:   tenantID,
		AllowedTenantIDs: []string{tenantID},
	}
}

func welcomeFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// ConversationWelcome returns the explicit mode catalog plus the welcome copy
// and suggested questions for one optional assistant target.
func (s *Service) ConversationWelcome(ctx context.Context, tenantID, actorID, kind, targetID, lang string) (*ConversationWelcome, error) {
	lang = conversationWelcomeLanguage(lang)
	kind = strings.ToLower(strings.TrimSpace(kind))
	targetID = strings.TrimSpace(targetID)
	if kind != "" {
		switch kind {
		case "chat", "search", "agent":
		default:
			return nil, httperr.BadRequest(40000, "kind must be chat, search or agent")
		}
	}
	if targetID != "" && kind == "" {
		return nil, httperr.BadRequest(40000, "kind is required when target_id is provided")
	}

	out := &ConversationWelcome{
		Modes: conversationWelcomeModes(lang),
		Kind:  kind,
		Mode:  conversationWelcomeModeForKind(kind),
	}
	if targetID != "" {
		out.TargetID = targetID
	}
	defaultWelcome, defaultQuestions := conversationWelcomeDefaults(lang, kind)
	out.Welcome = defaultWelcome
	out.SuggestedQuestions = defaultQuestions
	out.Source = "default"

	if targetID == "" && kind == "" {
		out.SuggestedQuestions = []string{}
		out.Welcome = ""
		return out, nil
	}
	if targetID == "" {
		return out, nil
	}

	scope := currentTenantScope(tenantID)
	var (
		templateID      string
		templateVersion int64
		configJSON      string
	)
	switch kind {
	case "chat":
		cs, err := s.GetChatForScope(ctx, scope, targetID, actorID)
		if err != nil {
			return nil, err
		}
		templateID = cs.ScenarioTemplateID
		templateVersion = cs.ScenarioTemplateVersion
		configJSON = cs.ConfigJSON
	case "search":
		sa, err := s.GetSearchAppForScope(ctx, scope, targetID, actorID)
		if err != nil {
			return nil, err
		}
		templateID = sa.ScenarioTemplateID
		templateVersion = sa.ScenarioTemplateVersion
	case "agent":
		agent, err := s.GetAgentForScope(ctx, scope, targetID, actorID)
		if err != nil {
			return nil, err
		}
		templateID = agent.ScenarioTemplateID
		templateVersion = agent.ScenarioTemplateVersion
	}

	var (
		templateWelcome    string
		templateQuestions  []string
		assistantWelcome   string
		assistantQuestions []string
	)
	if strings.TrimSpace(templateID) != "" {
		asset, err := s.ResolveScenarioTemplateAsset(ctx, tenantID, templateID)
		if err != nil {
			return nil, err
		}
		if asset != nil {
			if asset.LatestVersion > 0 && templateVersion > 0 && templateVersion < asset.LatestVersion {
				if selected, err := s.Store.GetScenarioTemplateVersion(ctx, asset.TenantID, templateID, templateVersion); err == nil && selected != nil {
					asset = &model.ScenarioTemplateAsset{
						ID: asset.ID, TenantID: asset.TenantID, PayloadJSON: selected.PayloadJSON,
						LatestVersion: asset.LatestVersion, Key: asset.Key, Name: asset.Name,
					}
				}
			}
			if payload, err := parseTemplatePayload(asset.PayloadJSON); err == nil {
				prompt, _ := resolveCatalogInstantiationDefaults(payload)
				templateWelcome = welcomeFirstNonEmpty(templatePromptTranslation(payload, lang), prompt.Prologue)
				if tr, ok := localizedTranslation(payload.Translations, lang); ok && len(tr.SampleQuestions) > 0 {
					templateQuestions = cleanWelcomeQuestions(tr.SampleQuestions)
				}
				if len(templateQuestions) == 0 {
					templateQuestions = cleanWelcomeQuestions(payload.SampleQuestions)
				}
			}
		}
	}
	if kind == "chat" {
		assistantWelcome, assistantQuestions = assistantWelcomeFromConfig(configJSON)
	}
	if templateWelcome != "" || len(templateQuestions) > 0 {
		out.Source = "template"
	}
	if templateWelcome == "" && assistantWelcome != "" {
		if out.Source == "default" {
			out.Source = "assistant"
		}
	}
	if len(templateQuestions) == 0 && len(assistantQuestions) > 0 && out.Source == "default" {
		out.Source = "assistant"
	}
	if templateWelcome != "" {
		out.Welcome = templateWelcome
	} else if assistantWelcome != "" {
		out.Welcome = assistantWelcome
	}
	if len(templateQuestions) > 0 {
		out.SuggestedQuestions = templateQuestions
	} else if len(assistantQuestions) > 0 {
		out.SuggestedQuestions = assistantQuestions
	}
	return out, nil
}
