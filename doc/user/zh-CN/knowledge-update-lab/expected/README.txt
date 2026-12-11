expected/ 里放实测读数原文，每份都由脚本生成、原样保存，不改一个字：

  单表包
    readings-20261209.md           verify.py 的 27 条（V1–V25），2026-12-09 27/27 PASS
    drill-20261209.log             引擎面 source-drill 的 53 条原始日志（878.6s）

  多表包
    readings-multi-20261210.md     verify_multi.py 的 24 条（M1–M12），2026-12-10 24/24 PASS
    provision-multi-20261210.log   provision_multi.py --rebuild 的建场全文
    verify-multi-20261210.log      verify_multi.py 的验收全文（逐条 PASS 行）
    drill-multi-20261211.log       run_drill.py --only multi 的 15 条（MT0–MT14），2026-12-11 15/15 PASS
    drill-multi-20261211-0925.log  同一段的复跑：改完向导「校验闸门」后 15/15 PASS（147.1s）
    drill-limit-20261211.log       run_drill.py --only limit 的 10 条（LT0–LT9），2026-12-11 10/10 PASS（17.6s）

  六类源可用性演练与删除语义
    readings-six-20261211.md         六类源可用性演练的 31 条读数（配置→预览→试读→同步→检索），2026-12-11 31/31 PASS
    readings-six-20261211.json       同上一跑的机读版（逐条 id / 成败 / 原文 detail）
    shots-six-20261211/             同上一跑的 18 张截图 + 每张的页面文本
    readings-delete-20261211.md      删除语义（保留 / 一并下架）的 14 条与界面 4 张，2026-12-11 14/14 PASS
    readings-delete-20261211.json    同上的机读版（tmp/drill/delete_semantics.py 原样输出）
    shots-delete-20261211/           同上的 4 张截图 + 页面文本

  界面侧（保存上限 / 校验闸门）
    readings-save-20261211.md       ui_save_limit.py 的 3 条（S1–S3），2026-12-11 3/3 PASS（20.3s）
    readings-gate-20261211.md       ui_gate.py 的 3 条（G1–G3），2026-12-11 两轮 3/3 PASS（27.0s / 26.3s）
                                    同一天 11:13 又跑一轮不带 --shots，证明可反复跑；两份共用 lab_burst，
                                    各跑各的、跑完各自 DROP SCHEMA，互不留尾巴
    readings-gate-20261211b.md      同一条用例重建脚本后的复跑：2026-12-11 20:17 3/3 PASS（27.6s），
                                    读数与 11:12 那一轮逐项对得上。差别只有一处解释：页脚之外还挂着上
                                    一步「连接可用」的成功提示条（success），所以“请求级错误条”只数
                                    错误类 toast，成功条另记 toasts= 一列。
    shots-gate-20261211b/           同上一跑的 3 张截图 + 每张的页面文本

  live-ids.json / live-ids-multi.json 是脚本随手记的现场 id（连接器、数据集），
  不是读数；teardown.py 会把它们删掉。

  发布物里的平台地址一律写成 <平台地址>，真实地址只留在本机 localenv/：
  读数是原样保存的，但那一串私网地址是这台机器的手机号，不该跟着发布物走。
