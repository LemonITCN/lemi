# 订单分析报告

本报告覆盖 Markdown 的全部块与行内元素，三端 `--selftest` 用它出图核对。

## 行内元素

普通文字、*斜体*、**粗体**、~~删除线~~、`行内代码`，以及[官网链接](https://lemonit.cn)和自动链接 https://example.com/docs 。
软换行会变成空格
接在同一段；硬换行用两个空格结尾  
就到了下一行。

### 列表

- 无序列表第一项
- 第二项带 **粗体**
  - 嵌套项 A
  - 嵌套项 B
- 第三项

1. 有序列表
2. 第二步
   1. 嵌套有序

- [x] 已完成的任务
- [ ] 未完成的任务

> 引用块里的说明文字。
>
> - 引用里的列表

### 表格

| 城市 | 订单数 | 占比 |
| :--- | ---: | :---: |
| 上海 | 1,204 | 32% |
| 北京 | 986 | 26% |
| 深圳 | ~~0~~ | `n/a` |

### 代码

```sql
-- 按城市统计订单
SELECT city, COUNT(*) AS orders
FROM orders
WHERE created_at >= '2026-01-01'
GROUP BY city
ORDER BY orders DESC;
```

```mongo
db.orders.find({status: "paid", amount: {$gt: 100}}).sort({amount: -1})
```

### 图

```mermaid
flowchart LR
    A[下单] --> B{已支付?}
    B -->|是| C[发货]
    B -->|否| D[取消]
```

```lemi-chart 01m8c0j6w5x0r1pbq2n3k4h5g6```

```lemi-table 01m8c0j6w5x0r1pbq2n3k4h5g7
各城市订单数
```

---

HTML 不渲染，原样显示：<b>不是粗体</b>。
