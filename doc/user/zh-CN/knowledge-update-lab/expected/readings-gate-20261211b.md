# 校验闸门读数（G1–G3）· 2026-12-11 20:17

对象：`http://<平台地址>:19193`；源库 schema `lab_burst`（101 张表，自建自删）；数据集「lab-校验闸门验收」（跑完删掉）。

**3/3 PASS**

| 用例 | 读数 |
| --- | --- |
| G1.request-failed-blocks | PASS · 页脚「这次校验没有拿到结论，请点「校验全部」重试」| 在页脚=True | disabled 属性=True / isDisabled=True | 行上红标=0（应 0）| 请求级错误条=0 | 被掐掉的请求=1 |
| G2.validating-blocks | PASS · 页脚「正在校验表映射，结果出来再继续」| 在页脚=True | disabled 属性=True / isDisabled=True | 行上红标=0（应 0）| 请求级错误条=0 |
| G3.rows-with-errors-blocks | PASS · 页脚「有表存在校验错误，请按红色标记修正」| 在页脚=True | disabled 属性=True / isDisabled=True | 行上红标=101（应 101）| 请求级错误条=0 | 校验应答=['400'] |

## 三态的造法（都是真的，没有 mock 页面）

1. G1：进第 3 步之前把 `POST /connectors/tables/validate` 用 `route.abort` 掐掉，等于校验接口挂了 —— 进第 3 步的自动校验拿不到结论。
2. G2：同一条路由延迟 12 秒再放行，点「实跑探测 / 校验全部」，请求还在飞的时候读页脚。
3. G3：放开路由，等那次请求真的回来（101 张必撞 40344）—— 结论到了，拦的理由从「请求」换成「行」。

## 原文（结构断言读到的东西）

```
validate: calls=2 failed=1 replies=400
```

```
G1-missing: hint="这次校验没有拿到结论，请点「校验全部」重试" fromFooter=true nextDisabled=true nextIsDisabled=true rowsWithErrors=0 requestErrors=0 inlineAlerts=1 topSentence=false toasts=success:连接可用，读到 101 张表的映射建议 validate(calls=1 failed=1 replies=)
G2-validating: hint="正在校验表映射，结果出来再继续" fromFooter=true nextDisabled=true nextIsDisabled=true rowsWithErrors=0 requestErrors=0 inlineAlerts=0 topSentence=false toasts=success:连接可用，读到 101 张表的映射建议 validate(calls=2 failed=1 replies=)
G3-verdict: hint="有表存在校验错误，请按红色标记修正" fromFooter=true nextDisabled=true nextIsDisabled=true rowsWithErrors=101 requestErrors=0 inlineAlerts=1 topSentence=true toasts=无 validate(calls=2 failed=1 replies=400)
```

页脚那句话读的是「下一步」按钮**左边那个兄弟节点**，所以三条读数同时写了 `fromFooter`（不是行编辑器里的东西）与 `nextDisabled`（按钮真带属性）——只看句子分不出「页面某处正好有这句话」和「它就是拦住你的那句」。
