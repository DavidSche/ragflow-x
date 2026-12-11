-- 示范实例 · 「101 张表」这个现场（两条界面用例共用：保存上限 S1–S3、校验闸门 G1–G3）
--
-- 为什么正好 101 张：上限是 100，101 是「刚好超一张」。这个数两边都用得上——
--   保存用例：降到 100 张就能拿到一个真结论让闸松开，留着 101 张就必撞 40344；
--   闸门用例：101 张的自动校验一定给出「有表不通过」，正好当第三种状态。
-- 表要的不是内容，是「数得清」和「每张都映射得动」：同一形状（`id` 主键、
-- `title`/`body` 必填、`updated_at` 有默认值），每张一行数据，向导里每张都是 ready。
--
-- 为什么单独一个 schema：`public` 里躺着历次 drill 的表，混进去「已选 N 张」就没人
-- 能解释了。用完就 DROP —— 两条用例都会自己删，跑挂了手动删一下即可。
--
-- 幂等：先 DROP SCHEMA 再建。以能建 schema 的账号执行（151 上是 superuser）。

DROP SCHEMA IF EXISTS lab_burst CASCADE;
CREATE SCHEMA lab_burst;

DO $$
DECLARE i int; name text;
BEGIN
  FOR i IN 1..101 LOOP
    name := 'lab_burst.t' || lpad(i::text, 3, '0');
    EXECUTE format('CREATE TABLE %s (id integer PRIMARY KEY, title text NOT NULL, '
                   'body text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now())', name);
    EXECUTE format('INSERT INTO %s (id, title, body) VALUES (1, %L, %L)',
                   name, '第 ' || i || ' 张表', '示范一行：让这张表在向导里是 ready。');
  END LOOP;
END $$;

SELECT count(*) FROM information_schema.tables WHERE table_schema = 'lab_burst';
