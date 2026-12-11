-- 手册截图现场用：源库在 baseline 之外多出一张表，第 3 步的「待纳入」才有东西可讲。
DROP TABLE IF EXISTS kb_demo.kb_sop_changes;

CREATE TABLE kb_demo.kb_sop_changes (
    id         integer PRIMARY KEY,
    title      text NOT NULL,
    body       text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO kb_demo.kb_sop_changes (id, title, body) VALUES
(1, '动火作业分级调整', '一级动火审批权限上收至企业主要负责人，自下月一日起执行。'),
(2, '高处作业票有效期缩短', '高处作业票有效期由七日缩短至三日，超期须重新签票。'),
(3, '临时用电新增漏保检测', '临时用电每月检测一次漏电保护器动作电流并留档。');
