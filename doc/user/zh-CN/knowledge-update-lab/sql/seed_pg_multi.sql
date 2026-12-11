-- 演示实例（多表）：一个 schema 里四张表 + 一个视图，四种角色一次摆齐。
--
--   kb_demo.kb_sop_articles   10 行  主力表，映射完整（PK、时间列、软删、排除列）
--   kb_demo.kb_sop_forms       4 行  第二张表，主键值与主力表重名（都是 1、2…）
--   kb_demo.kb_sop_notices     3 行  首轮也在绑定里；下线演示用的就是它
--   kb_demo.kb_sop_audit_log   6 行  **没有主键**：向导里显示「无身份列」，要人就地补身份列
--   kb_demo.v_sop_titles       视图  让「源库共 N 张表、M 个视图」有一个真实分母
--
-- 为什么单独一个 schema：rgx_src.public 里躺着历次 drill 的表，向导第 3 步的
-- 「源库共 N 张表」会变成一个没人能解释的数字。演示要的是能数清的四张表。
--
-- 幂等：先 DROP SCHEMA 再重建，重复执行就是「把源恢复成基线」。
-- 需要以 superuser 执行（建 schema），建完把对象交给 rgx_test —— 之后的
-- 「加一列 / 撤权限」都能用普通账号做，手册里的每一步才都是人能做的动作。

DROP SCHEMA IF EXISTS kb_demo CASCADE;
CREATE SCHEMA kb_demo AUTHORIZATION rgx_test;
SET ROLE rgx_test;

CREATE TABLE kb_demo.kb_sop_articles (
    id          text PRIMARY KEY,
    title       text        NOT NULL,
    body        text        NOT NULL,
    category    text,
    owner       text,
    secret_note text,
    is_deleted  boolean     NOT NULL DEFAULT false,
    updated_at  timestamptz NOT NULL DEFAULT now()
);

INSERT INTO kb_demo.kb_sop_articles (id, title, body, category, owner, secret_note, is_deleted, updated_at) VALUES
('SOP-0001', '受限空间作业审批', '进入受限空间前必须完成氧含量、可燃气体、有毒气体三项检测，检测记录随作业票一并归档。审批人不得由作业负责人兼任。', '作业许可', '安全部', '内部备注：票号 SPACE-2026-001，承包商甲。', false, '2026-11-01T09:00:00+08:00'),
('SOP-0002', '动火作业分级管理', '一级动火作业由企业主要负责人审批，二级动火由安全部门审批。动火前必须清除半径十米内的可燃物。', '作业许可', '安全部', '内部备注：票号 HOT-2026-002。', false, '2026-11-01T09:05:00+08:00'),
('SOP-0003', '高处作业安全带使用', '两米以上高处作业必须系挂安全带，安全带应高挂低用，挂点强度不低于两千牛顿。', '个体防护', '设备部', '内部备注：抽检批次 HARNESS-3。', false, '2026-11-01T09:10:00+08:00'),
('SOP-0004', '临时用电三级配电', '施工现场临时用电实行总配电箱、分配电箱、开关箱三级配电，两级漏电保护。', '电气安全', '设备部', '内部备注：临电编号 TEMP-2026-4。', false, '2026-11-01T09:15:00+08:00'),
('SOP-0005', '应急演练频次要求', '综合应急预案每年至少演练一次，专项应急预案每半年至少演练一次，演练后十五日内完成评估报告。', '应急管理', '综合办', '内部备注：演练记录单 DRILL-2026-5。', false, '2026-11-01T09:20:00+08:00'),
('SOP-0006', '危险化学品入库登记', '危险化学品入库前核对安全技术说明书与标签，双人验收，登记台账保存三年。', '危化品', '仓储部', '内部备注：供应商资质编号 CHEM-6。', false, '2026-11-01T09:25:00+08:00'),
('SOP-0007', '特种设备定期检验', '起重机械每两年检验一次，压力容器每年检验一次，检验合格标志张贴于设备本体。', '设备管理', '设备部', '内部备注：检验机构代码 TZ-7。', false, '2026-11-01T09:30:00+08:00'),
('SOP-0008', '承包商入场教育', '承包商入场前完成三级安全教育，累计学时不少于二十四学时，考核不合格不得入场。', '相关方管理', '安全部', '内部备注：承包商库编号 CTR-8。', false, '2026-11-01T09:35:00+08:00'),
('SOP-0009', '粉尘作业防护', '粉尘作业场所配备符合标准的防尘口罩，每班更换滤棉，作业区每月检测一次粉尘浓度。', '职业健康', '安全部', '内部备注：检测报告编号 DUST-9。', false, '2026-11-01T09:40:00+08:00'),
('SOP-0010', '事故报告时限', '发生生产安全事故后，现场人员立即报告负责人，企业一小时内报告属地应急管理部门。', '事故管理', '综合办', '内部备注：值班电话内线 8110。', false, '2026-11-01T09:45:00+08:00');

-- 第二张表：主键值故意也用 1、2、3、4（和 notices 撞值）。
-- 身份里不带表名时，这一张表的第一行会顶掉另一张表的第一行 —— 手册第二章讲的就是它。
CREATE TABLE kb_demo.kb_sop_forms (
    id         integer PRIMARY KEY,
    title      text        NOT NULL,
    body       text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO kb_demo.kb_sop_forms (id, title, body, updated_at) VALUES
(1, '动火作业票', '动火作业票由申请单位填写，安全部门审批后生效；一票一处、一日一票，作业结束后由监护人签字关闭。', '2026-11-02T09:00:00+08:00'),
(2, '受限空间作业票', '作业票须载明空间编号、检测数据与监护人；检测合格后三十分钟内必须开始作业，超时重新检测。', '2026-11-02T09:10:00+08:00'),
(3, '高处作业票', '高处作业票注明作业高度与坠落半径；五级以上大风、暴雨、大雾天气不得作业。', '2026-11-02T09:20:00+08:00'),
(4, '临时用电票', '临时用电票有效期不超过十五日，到期须重新申请；用电设备拆除后由电工确认断电并收回票证。', '2026-11-02T09:30:00+08:00');

CREATE TABLE kb_demo.kb_sop_notices (
    id         integer PRIMARY KEY,
    title      text        NOT NULL,
    body       text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO kb_demo.kb_sop_notices (id, title, body, updated_at) VALUES
(1, '关于开展冬季安全生产大检查的通知', '自十一月十五日起开展冬季安全生产大检查，重点检查取暖设备、临时用电与消防通道，十二月二十日前完成整改。', '2026-11-03T09:00:00+08:00'),
(2, '承包商安全管理专项通报', '第三季度承包商专项检查发现脚手架搭设不规范两起，已停工整改；各相关部门举一反三，两周内完成自查。', '2026-11-03T09:10:00+08:00'),
(3, '危险作业报备渠道调整的通知', '自下月起危险作业报备统一走移动端审批，纸质报备单停止使用；未在系统内报备的作业一律视为违章。', '2026-11-03T09:20:00+08:00');

-- 没主键的表：向导里会显示「无身份列」、默认不勾选。它有 ticket_ref（每行不同），
-- 所以人能就地补一个身份列把它纳入 —— 这正是手册里「就地补身份列」那一段。
CREATE TABLE kb_demo.kb_sop_audit_log (
    ticket_ref text        NOT NULL,
    actor     text        NOT NULL,
    action    text        NOT NULL,
    at        timestamptz NOT NULL DEFAULT now()
);

INSERT INTO kb_demo.kb_sop_audit_log (ticket_ref, actor, action, at) VALUES
('AUD-2026-001', '张伟', '审批通过动火作业票', '2026-11-04T08:30:00+08:00'),
('AUD-2026-002', '李娜', '驳回受限空间作业申请：检测数据缺失', '2026-11-04T09:10:00+08:00'),
('AUD-2026-003', '王强', '关闭高处作业票', '2026-11-04T10:00:00+08:00'),
('AUD-2026-004', '张伟', '签发临时用电票', '2026-11-04T10:20:00+08:00'),
('AUD-2026-005', '赵敏', '登记危化品入库', '2026-11-04T11:00:00+08:00'),
('AUD-2026-006', '李娜', '上报事故初报', '2026-11-04T11:30:00+08:00');

-- 让「估算行数」这一列有真实数字（不 ANALYZE 时它是空的，界面会显示「—」）。
ANALYZE kb_demo.kb_sop_articles;
ANALYZE kb_demo.kb_sop_forms;
ANALYZE kb_demo.kb_sop_notices;
ANALYZE kb_demo.kb_sop_audit_log;

CREATE VIEW kb_demo.v_sop_titles AS
    SELECT id, title, category FROM kb_demo.kb_sop_articles WHERE is_deleted = false;

RESET ROLE;
GRANT USAGE ON SCHEMA kb_demo TO rgx_test;
GRANT SELECT ON ALL TABLES IN SCHEMA kb_demo TO rgx_test;
