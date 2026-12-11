# 多表示范实例验收读数（2026-12-10 23:28:05）

24/24 PASS

| 用例 | 结果 | 读数 |
| --- | --- | --- |
| M1.first-run-per-table | PASS | status=succeeded +17 ~0 -0 =0 !0 | kb_sop_articles+10; kb_sop_forms+4; kb_sop_notices+3 |
| M2.identity-carries-table | PASS | 文档=17 forms__id=1=['postgresql:rgx_src:kb_demo.kb_sop_forms:kb_sop_forms__id=1.md'] notices__id=1=['postgresql:rgx_src:kb_demo.kb_sop_notices:kb_sop_notices__id=1.md'] |
| M3.no-change-skipped | PASS | status=succeeded +0 ~0 -0 =17 !0 |
| M4a.preview-sees-one | PASS | preview changed=1 |
| M4b.change-stays-in-its-table | PASS | status=succeeded +0 ~1 -0 =16 !0 | forms={'status': 'ok', 'added': 0, 'changed': 1, 'deleted': 0, 'skipped': 3, 'failed': 0} |
| M5.answer-layer-catches-up | PASS | 检索命中新句子 FORM-2026-01 |
| M6a.pending-lists-new-table | PASS | pending=['kb_sop_audit_log', 'kb_sop_changes', 'v_sop_titles'] |
| M6b.blocked-row-has-no-identity | PASS | kb_sop_audit_log primary_key=None |
| M7a.adopt-accepted | PASS | POST /tables -> 200 {"code": 0, "message": "ok", "data": {"table": "kb_sop_changes", "validate": {"ok": true, "probe": true, "tables": [{"table": "kb_sop_changes", "ok": true, "primary_key": ["id"], "probes": [{"field":  |
| M7b.spec-gained-one-table | PASS | tables=['kb_sop_articles', 'kb_sop_forms', 'kb_sop_notices', 'kb_sop_changes'] |
| M7c.only-new-table-published | PASS | status=succeeded +3 ~0 -0 =17 !0 |
| M8a.retire-preview-sizes-it | PASS | documents=3 live=20 mass_removal_required=False |
| M8b.small-removal-needs-no-approval | PASS | 3/20 未过 20%，不需要勾确认 |
| M8c.retire-tombstones-and-removes | PASS | tombstoned=3 tables=['kb_sop_articles', 'kb_sop_forms', 'kb_sop_changes'] 活文档=17（10+4+3，notices 的 3 篇已退役） |
| M8d.no-resurrection | PASS | status=succeeded +0 ~0 -0 =17 !0 |
| M9a.put-shrink-refused | PASS | PUT -> 409 {"code": 40349, "message": "connector table removal needs the retire endpoint: kb_sop_forms (4 live document(s)); POST /api/v1/connectors/8ca1f8f516ad46cfac1682a991cb47a4/tables/retire", "trace_id": "163984ca-2de4-4071-91c2-538752fea8ab"} |
| M9b.refused-write-wrote-nothing | PASS | tables 仍是 ['kb_sop_articles', 'kb_sop_forms', 'kb_sop_changes'] |
| M10a.drift-blocks-the-run | PASS | status=failed +0 ~0 -0 =0 !0 err=connector schema changed; preview and re-accept the new shape before syncing again: in effect multi-schema/v1:e4512fc96d2edd52d0997fc41e9350ed, observed multi-s |
| M10b.preview-says-the-shape-changed | PASS | preview schema_changed=True fingerprint=multi-schema/v1:3a15fb0fc0f08bebec1957c9 |
| M10c.accepting-the-shape-republishes-nothing | PASS | status=succeeded +0 ~0 -0 =17 !0 |
| M11a.one-table-fails-the-run-is-partial | PASS | status=partial +0 ~0 -0 =13 !0 err=kb_sop_forms: connector scan failed: ERROR: permission denied for table kb_sop_forms (SQLSTATE 42501) | forms={'status': 'failed', 'added': 0, 'changed': 0, 'deleted': 0, 'skipped': 0, 'failed': 0} |
| M11b.failed-table-keeps-its-documents | PASS | 活文档=17，其中 forms 4 篇（读不动不等于删掉） |
| M11c.recovers-next-round | PASS | status=succeeded +0 ~0 -0 =17 !0 |
| M12.freshness-grouped-by-table | PASS | tables=['kb_sop_articles', 'kb_sop_changes', 'kb_sop_forms', 'kb_sop_notices'] |
