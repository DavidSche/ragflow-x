package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// Knowledge governance E1 handlers (doc/develop/435 §3). Decoding is strict:
// unknown top-level or nested keys, wrong JSON types, and trailing values are
// rejected with 400 + 40000, and no implicit string/number/bool conversions are
// performed.

type governanceJSONMap map[string]json.RawMessage

func governanceBadJSON(msg string) error {
	return httperr.BadRequest(40000, msg)
}

func decodeGovernanceJSONObject(c *gin.Context) (governanceJSONMap, error) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, governanceBadJSON("invalid json body")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, governanceBadJSON("request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj governanceJSONMap
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, governanceBadJSON("invalid json body")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, governanceBadJSON("invalid json body")
	}
	return obj, nil
}

func decodeGovernanceRawObject(raw json.RawMessage, what string) (governanceJSONMap, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, governanceBadJSON(what + " must be an object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj governanceJSONMap
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, governanceBadJSON(what + " must be an object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, governanceBadJSON(what + " must be an object")
	}
	return obj, nil
}

func governanceRejectUnknownKeys(obj governanceJSONMap, allowed ...string) error {
	set := make(map[string]bool, len(allowed))
	for _, k := range allowed {
		set[k] = true
	}
	for k := range obj {
		if !set[k] {
			return governanceBadJSON("unknown field: " + k)
		}
	}
	return nil
}

func governanceIsNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func governanceDecodeString(raw json.RawMessage, what string) (string, error) {
	if governanceIsNull(raw) {
		return "", governanceBadJSON(what + " must be a string")
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", governanceBadJSON(what + " must be a string")
	}
	return v, nil
}

func governanceDecodeNullableString(raw json.RawMessage, what string) (*string, error) {
	if governanceIsNull(raw) {
		return nil, nil
	}
	v, err := governanceDecodeString(raw, what)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func governanceDecodeInt64(raw json.RawMessage, what string) (int64, error) {
	if governanceIsNull(raw) {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	num, ok := v.(json.Number)
	if !ok {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	if strings.ContainsAny(num.String(), ".eE") {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	n, err := strconv.ParseInt(num.String(), 10, 64)
	if err != nil {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	return n, nil
}

func governanceDecodeInt(raw json.RawMessage, what string) (int, error) {
	n, err := governanceDecodeInt64(raw, what)
	if err != nil {
		return 0, err
	}
	if int64(int(n)) != n {
		return 0, governanceBadJSON(what + " must be an integer")
	}
	return int(n), nil
}

func governanceDecodeNullableInt(raw json.RawMessage, what string) (*int, error) {
	if governanceIsNull(raw) {
		return nil, nil
	}
	n, err := governanceDecodeInt(raw, what)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func governanceDecodeBool(raw json.RawMessage, what string) (bool, error) {
	if governanceIsNull(raw) {
		return false, governanceBadJSON(what + " must be a boolean")
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		var f float64
		if err2 := json.Unmarshal(raw, &f); err2 == nil {
			return false, governanceBadJSON(what + " must be a boolean")
		}
		return false, governanceBadJSON(what + " must be a boolean")
	}
	return v, nil
}

func governanceDecodeNonNegativeVersion(obj governanceJSONMap, key string) (*int64, error) {
	raw, ok := obj[key]
	if !ok {
		return nil, governanceBadJSON(key + " is required")
	}
	n, err := governanceDecodeInt64(raw, key)
	if err != nil {
		return nil, err
	}
	if n < 0 {
		return nil, governanceBadJSON(key + " must be a non-negative integer")
	}
	return &n, nil
}

func governanceOptionalNullableString(obj governanceJSONMap, key string) (service.OptionalString, error) {
	raw, ok := obj[key]
	if !ok {
		return service.OptionalString{}, nil
	}
	v, err := governanceDecodeNullableString(raw, key)
	if err != nil {
		return service.OptionalString{}, err
	}
	return service.OptionalString{Set: true, Value: v}, nil
}

// GET /api/v1/knowledge-lifecycle/governance-defaults
func getGovernanceDefaults(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, _, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.GetGovernanceDefaults(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// PUT /api/v1/knowledge-lifecycle/governance-defaults
func putGovernanceDefaults(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	obj, err := decodeGovernanceJSONObject(c)
	if err != nil {
		response.Err(c, err)
		return
	}
	if err := governanceRejectUnknownKeys(obj,
		"expected_policy_version", "default_owner_team_id", "default_sensitivity",
		"default_business_domain", "default_validity_mode", "default_validity_days",
		"default_review_interval_days", "reason"); err != nil {
		response.Err(c, err)
		return
	}
	in := service.GovernanceDefaultsPutInput{}
	in.ExpectedPolicyVersion, err = governanceDecodeNonNegativeVersion(obj, "expected_policy_version")
	if err != nil {
		response.Err(c, err)
		return
	}
	for _, key := range []string{"default_owner_team_id", "default_sensitivity", "default_business_domain", "default_validity_mode", "default_validity_days", "default_review_interval_days", "reason"} {
		if _, ok := obj[key]; !ok {
			response.Err(c, governanceBadJSON(key+" is required"))
			return
		}
	}
	if in.DefaultOwnerTeamID, err = governanceDecodeNullableString(obj["default_owner_team_id"], "default_owner_team_id"); err != nil {
		response.Err(c, err)
		return
	}
	if in.DefaultSensitivity, err = governanceDecodeNullableString(obj["default_sensitivity"], "default_sensitivity"); err != nil {
		response.Err(c, err)
		return
	}
	if in.DefaultBusinessDomain, err = governanceDecodeNullableString(obj["default_business_domain"], "default_business_domain"); err != nil {
		response.Err(c, err)
		return
	}
	if in.DefaultValidityMode, err = governanceDecodeNullableString(obj["default_validity_mode"], "default_validity_mode"); err != nil {
		response.Err(c, err)
		return
	}
	if in.DefaultValidityDays, err = governanceDecodeNullableInt(obj["default_validity_days"], "default_validity_days"); err != nil {
		response.Err(c, err)
		return
	}
	if in.DefaultReviewIntervalDays, err = governanceDecodeNullableInt(obj["default_review_interval_days"], "default_review_interval_days"); err != nil {
		response.Err(c, err)
		return
	}
	var reasonPtr *string
	if reasonPtr, err = governanceDecodeNullableString(obj["reason"], "reason"); err != nil {
		response.Err(c, err)
		return
	}
	in.Reason = reasonPtr
	tenantID, userID, _ := governanceContext(c)
	ctx := service.WithGovernanceRequestID(c.Request.Context(), c.GetString("request_id"))
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.PutGovernanceDefaults(ctx, tenantID, userID, in)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// GET /api/v1/datasets/:id/governance
func getDatasetGovernance(c *gin.Context) {
	if err := authorizeResource(c, "dataset", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.GetDatasetGovernance(c.Request.Context(), tenantID, userID, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

func governanceDecodeConfirmField(field string, raw json.RawMessage) (service.ConfirmFieldInput, error) {
	obj, err := decodeGovernanceRawObject(raw, "fields."+field)
	if err != nil {
		return service.ConfirmFieldInput{}, err
	}
	out := service.ConfirmFieldInput{}
	switch field {
	case "owner":
		if err := governanceRejectUnknownKeys(obj, "owner_id", "owner_team_id", "reason"); err != nil {
			return out, err
		}
		if raw, ok := obj["owner_id"]; ok {
			v, err := governanceDecodeNullableString(raw, "owner_id")
			if err != nil {
				return out, err
			}
			out.Owner = &service.OwnerConfirmInput{}
			out.Owner.OwnerID = v
		}
		if raw, ok := obj["owner_team_id"]; ok {
			v, err := governanceDecodeNullableString(raw, "owner_team_id")
			if err != nil {
				return out, err
			}
			if out.Owner == nil {
				out.Owner = &service.OwnerConfirmInput{}
			}
			out.Owner.OwnerTeamID = v
		}
		if raw, ok := obj["reason"]; ok {
			v, err := governanceDecodeNullableString(raw, "reason")
			if err != nil {
				return out, err
			}
			out.Reason = v
		}
	case "sensitivity":
		if err := governanceRejectUnknownKeys(obj, "value", "reason"); err != nil {
			return out, err
		}
		rawValue, ok := obj["value"]
		if !ok {
			return out, governanceBadJSON("fields.sensitivity.value is required")
		}
		v, err := governanceDecodeString(rawValue, "fields.sensitivity.value")
		if err != nil {
			return out, err
		}
		out.Value = &v
		rawReason, ok := obj["reason"]
		if !ok || governanceIsNull(rawReason) {
			return out, governanceBadJSON("fields.sensitivity.reason is required")
		}
		r, err := governanceDecodeString(rawReason, "fields.sensitivity.reason")
		if err != nil {
			return out, err
		}
		out.Reason = &r
	case "business_domain":
		if err := governanceRejectUnknownKeys(obj, "value", "reason"); err != nil {
			return out, err
		}
		rawValue, ok := obj["value"]
		if !ok {
			return out, governanceBadJSON("fields.business_domain.value is required")
		}
		v, err := governanceDecodeString(rawValue, "fields.business_domain.value")
		if err != nil {
			return out, err
		}
		out.Value = &v
		if raw, ok := obj["reason"]; ok {
			r, err := governanceDecodeNullableString(raw, "fields.business_domain.reason")
			if err != nil {
				return out, err
			}
			out.Reason = r
		}
	case "validity":
		if err := governanceRejectUnknownKeys(obj, "mode", "expires_at", "reason"); err != nil {
			return out, err
		}
		rawMode, ok := obj["mode"]
		if !ok {
			return out, governanceBadJSON("fields.validity.mode is required")
		}
		mode, err := governanceDecodeString(rawMode, "fields.validity.mode")
		if err != nil {
			return out, err
		}
		out.Mode = &mode
		if raw, ok := obj["expires_at"]; ok {
			v, err := governanceDecodeNullableString(raw, "fields.validity.expires_at")
			if err != nil {
				return out, err
			}
			out.ExpiresAt = v
		}
		rawReason, ok := obj["reason"]
		if !ok || governanceIsNull(rawReason) {
			return out, governanceBadJSON("fields.validity.reason is required")
		}
		r, err := governanceDecodeString(rawReason, "fields.validity.reason")
		if err != nil {
			return out, err
		}
		out.Reason = &r
	case "review":
		if err := governanceRejectUnknownKeys(obj, "interval_days", "inherit_default", "reason"); err != nil {
			return out, err
		}
		if raw, ok := obj["interval_days"]; ok {
			v, err := governanceDecodeNullableInt(raw, "fields.review.interval_days")
			if err != nil {
				return out, err
			}
			out.IntervalDays = v
		}
		if raw, ok := obj["inherit_default"]; ok && !governanceIsNull(raw) {
			v, err := governanceDecodeBool(raw, "fields.review.inherit_default")
			if err != nil {
				return out, err
			}
			out.InheritDefault = &v
		} else if ok && governanceIsNull(raw) {
			return out, governanceBadJSON("fields.review.inherit_default must be a boolean")
		}
		if raw, ok := obj["reason"]; ok {
			r, err := governanceDecodeNullableString(raw, "fields.review.reason")
			if err != nil {
				return out, err
			}
			out.Reason = r
		}
	default:
		return out, governanceBadJSON("unsupported governance field")
	}
	return out, nil
}

// POST /api/v1/datasets/:id/governance/confirm
func confirmDatasetGovernance(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "confirm:own"); err != nil {
		response.Err(c, err)
		return
	}
	obj, err := decodeGovernanceJSONObject(c)
	if err != nil {
		response.Err(c, err)
		return
	}
	if err := governanceRejectUnknownKeys(obj, "expected_governance_version", "fields"); err != nil {
		response.Err(c, err)
		return
	}
	in := service.GovernanceConfirmInput{}
	in.ExpectedGovernanceVersion, err = governanceDecodeNonNegativeVersion(obj, "expected_governance_version")
	if err != nil {
		response.Err(c, err)
		return
	}
	rawFields, ok := obj["fields"]
	if !ok {
		response.Err(c, governanceBadJSON("fields is required"))
		return
	}
	fieldObj, err := decodeGovernanceRawObject(rawFields, "fields")
	if err != nil {
		response.Err(c, err)
		return
	}
	if len(fieldObj) == 0 {
		response.Err(c, governanceBadJSON("fields must not be empty"))
		return
	}
	in.Fields = make(map[string]service.ConfirmFieldInput, len(fieldObj))
	for field, raw := range fieldObj {
		switch field {
		case "owner", "sensitivity", "business_domain", "validity", "review":
		default:
			response.Err(c, governanceBadJSON("unsupported governance field: "+field))
			return
		}
		fi, err := governanceDecodeConfirmField(field, raw)
		if err != nil {
			response.Err(c, err)
			return
		}
		in.Fields[field] = fi
	}
	tenantID, userID, _ := governanceContext(c)
	ctx := service.WithGovernanceRequestID(c.Request.Context(), c.GetString("request_id"))
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.ConfirmDatasetGovernance(ctx, tenantID, userID, c.Param("id"), in)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// POST /api/v1/datasets/:id/governance/claim
func claimDatasetGovernance(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "confirm:own"); err != nil {
		response.Err(c, err)
		return
	}
	obj, err := decodeGovernanceJSONObject(c)
	if err != nil {
		response.Err(c, err)
		return
	}
	if err := governanceRejectUnknownKeys(obj, "expected_governance_version", "owner_team_id", "reason"); err != nil {
		response.Err(c, err)
		return
	}
	in := service.GovernanceClaimInput{}
	in.ExpectedGovernanceVersion, err = governanceDecodeNonNegativeVersion(obj, "expected_governance_version")
	if err != nil {
		response.Err(c, err)
		return
	}
	in.OwnerTeamID, err = governanceOptionalNullableString(obj, "owner_team_id")
	if err != nil {
		response.Err(c, err)
		return
	}
	if raw, ok := obj["reason"]; ok {
		r, err := governanceDecodeNullableString(raw, "reason")
		if err != nil {
			response.Err(c, err)
			return
		}
		in.Reason = r
	}
	tenantID, userID, _ := governanceContext(c)
	ctx := service.WithGovernanceRequestID(c.Request.Context(), c.GetString("request_id"))
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.ClaimDatasetGovernance(ctx, tenantID, userID, c.Param("id"), in)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// GET /api/v1/assets/:assetType/:assetId
func getAsset360(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.GetAsset360(c.Request.Context(), tenantID, userID, c.Param("assetType"), c.Param("assetId"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

func governanceQueryInt(c *gin.Context, key string, def int) (int, error) {
	raw, ok := c.GetQuery(key)
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, governanceBadJSON(key + " must be an integer")
	}
	return n, nil
}

// GET /api/v1/knowledge-lifecycle/governance-todos
func listGovernanceTodos(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	page, err := governanceQueryInt(c, "page", 1)
	if err != nil || page < 1 {
		if err == nil {
			err = governanceBadJSON("page must be at least 1")
		}
		response.Err(c, err)
		return
	}
	pageSize, err := governanceQueryInt(c, "page_size", 20)
	if err != nil || pageSize < 1 || pageSize > 100 {
		if err == nil {
			err = governanceBadJSON("page_size must be between 1 and 100")
		}
		response.Err(c, err)
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.ListGovernanceTodos(c.Request.Context(), tenantID, userID, service.GovernanceTodoFilter{
		Page:      page,
		PageSize:  pageSize,
		AssetType: c.Query("asset_type"),
		AssetID:   c.Query("asset_id"),
		ProjectID: c.Query("project_id"),
		Field:     c.Query("field"),
		TodoType:  c.Query("todo_type"),
		Priority:  c.Query("priority"),
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}
