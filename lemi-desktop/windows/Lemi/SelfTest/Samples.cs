namespace Lemi;

/// <summary>
/// 自测用的图表与 Mermaid 样例（docs/desktop.md §10「图表 19 种、Mermaid 7 种」）：交给真实核心的 render.chart / render.mermaid 排版，
/// 界面照绘制指令画出来存 PNG。图表对象的形状同 GET /charts/{id} 的 chart（kind: echarts，option 为 ECharts 配置的常用子集，§8.5）。
/// </summary>
internal static class Samples
{
    public static List<(string Name, JObj Chart)> Charts()
    {
        var list = new List<(string, JObj)>
        {
            ("bar", Chart("""
                {"title":{"text":"月度订单"},"legend":{},"tooltip":{"trigger":"axis"},
                 "dataset":{"source":[["month","orders","refunds"],["1月",63,5],["2月",65,4],["3月",85,7],["4月",58,3],["5月",66,6],["6月",65,2]]},
                 "xAxis":{"type":"category"},"yAxis":{"type":"value"},
                 "series":[{"type":"bar","encode":{"x":"month","y":"orders"}},{"type":"bar","encode":{"x":"month","y":"refunds"}}]}
                """)),
            ("bar-horizontal-stacked", Chart("""
                {"title":{"text":"各区域渠道销量"},"legend":{},"tooltip":{"trigger":"axis"},
                 "xAxis":{"type":"value"},"yAxis":{"type":"category","data":["华东","华北","华南","西南","东北"]},
                 "series":[{"name":"线上","type":"bar","stack":"total","label":{"show":true},"data":[320,302,301,334,390]},
                           {"name":"门店","type":"bar","stack":"total","data":[120,132,101,134,90]},
                           {"name":"分销","type":"bar","stack":"total","data":[220,182,191,234,290]}]}
                """)),
            ("line", Chart("""
                {"title":{"text":"日活跃用户"},"tooltip":{"trigger":"axis"},
                 "xAxis":{"type":"category","data":["周一","周二","周三","周四","周五","周六","周日"]},"yAxis":{"type":"value"},
                 "series":[{"name":"DAU","type":"line","data":[820,932,901,934,1290,1330,1320],
                            "markPoint":{"data":[{"type":"max"},{"type":"min"}]},"markLine":{"data":[{"type":"average"}]}}]}
                """)),
            ("line-time-log", Chart("""
                {"title":{"text":"表行数增长"},"tooltip":{"trigger":"axis"},"xAxis":{"type":"time"},"yAxis":{"type":"log"},
                 "series":[{"name":"orders","type":"line","showSymbol":false,
                            "data":[["2026-01-01",120],["2026-02-01",480],["2026-03-01",1900],["2026-04-01",5200],["2026-05-01",16000],["2026-06-01",42000]]}]}
                """)),
            ("area-stacked-smooth", Chart("""
                {"title":{"text":"流量来源"},"legend":{},"tooltip":{"trigger":"axis"},
                 "xAxis":{"type":"category","boundaryGap":false,"data":["00:00","04:00","08:00","12:00","16:00","20:00"]},"yAxis":{"type":"value"},
                 "series":[{"name":"搜索","type":"line","stack":"a","smooth":true,"areaStyle":{},"data":[120,132,301,434,390,330]},
                           {"name":"直接访问","type":"line","stack":"a","smooth":true,"areaStyle":{},"data":[220,182,191,234,290,330]},
                           {"name":"外链","type":"line","stack":"a","smooth":true,"areaStyle":{},"data":[150,232,201,154,190,330]}]}
                """)),
            ("pie", Chart(Pie("订单状态", "\"radius\":\"60%\""))),
            ("doughnut", Chart(Pie("支付方式", "\"radius\":[\"40%\",\"70%\"]"))),
            ("rose", Chart(Pie("退款原因", "\"radius\":[\"15%\",\"70%\"],\"roseType\":\"area\""))),
            ("scatter", Chart("""
                {"title":{"text":"客单价与订单量"},"tooltip":{},"xAxis":{"type":"value","name":"订单量"},"yAxis":{"type":"value","name":"客单价"},
                 "series":[{"type":"scatter","data":[[10,8.04],[8,6.95],[13,7.58],[9,8.81],[11,8.33],[14,9.96],[6,7.24],[4,4.26],[12,10.84],[7,4.82],[5,5.68]]}]}
                """)),
            ("bubble", Chart("""
                {"title":{"text":"城市客户分布"},"tooltip":{},"xAxis":{"type":"value","name":"人均消费"},"yAxis":{"type":"value","name":"复购率"},
                 "visualMap":{"show":false,"dimension":2,"min":10,"max":400,"inRange":{"symbolSize":[8,46]}},
                 "series":[{"type":"scatter","data":[[320,0.42,380,"上海"],[290,0.38,300,"北京"],[210,0.33,160,"杭州"],[180,0.29,120,"成都"],[150,0.25,90,"武汉"],[260,0.36,210,"深圳"],[120,0.21,40,"西安"]]}]}
                """)),
            ("heatmap", Heatmap()),
            ("funnel", Chart("""
                {"title":{"text":"转化漏斗"},"tooltip":{},"legend":{},
                 "series":[{"type":"funnel","sort":"descending","data":[{"name":"访问","value":100},{"name":"浏览商品","value":80},{"name":"加入购物车","value":60},{"name":"下单","value":40},{"name":"支付","value":20}]}]}
                """)),
            ("radar", Chart("""
                {"title":{"text":"数据库健康度"},"legend":{},
                 "radar":{"indicator":[{"name":"可用率","max":100},{"name":"延迟","max":100},{"name":"连接数","max":100},{"name":"慢查询","max":100},{"name":"磁盘","max":100}]},
                 "series":[{"type":"radar","data":[{"name":"生产","value":[98,70,60,40,80]},{"name":"测试","value":[90,85,30,70,50]}]}]}
                """)),
            ("sankey", Chart("""
                {"title":{"text":"订单流向"},"tooltip":{},
                 "series":[{"type":"sankey","data":[{"name":"下单"},{"name":"支付"},{"name":"取消"},{"name":"发货"},{"name":"退款"},{"name":"完成"}],
                            "links":[{"source":"下单","target":"支付","value":80},{"source":"下单","target":"取消","value":20},{"source":"支付","target":"发货","value":70},
                                     {"source":"支付","target":"退款","value":10},{"source":"发货","target":"完成","value":66},{"source":"发货","target":"退款","value":4}]}]}
                """)),
            ("treemap", Chart("""
                {"title":{"text":"表空间占用"},"tooltip":{},
                 "series":[{"type":"treemap","data":[{"name":"orders","value":420,"children":[{"name":"数据","value":300},{"name":"索引","value":120}]},
                            {"name":"order_items","value":260},{"name":"customers","value":180},{"name":"products","value":90},{"name":"stock_log","value":60}]}]}
                """)),
            ("sunburst", Chart("""
                {"title":{"text":"商品类目"},"tooltip":{},
                 "series":[{"type":"sunburst","radius":[0,"90%"],"data":[
                    {"name":"数码","children":[{"name":"手机","value":15},{"name":"电脑","value":10},{"name":"配件","value":6}]},
                    {"name":"家居","children":[{"name":"家具","value":8},{"name":"厨具","value":5}]},
                    {"name":"服饰","children":[{"name":"男装","value":7},{"name":"女装","value":9}]}]}]}
                """)),
            ("boxplot", Chart("""
                {"title":{"text":"各渠道客单价分布"},"tooltip":{},"xAxis":{"type":"category","data":["线上","门店","分销"]},"yAxis":{"type":"value"},
                 "series":[{"type":"boxplot","data":[[850,940,980,1050,1130],[760,820,880,930,1010],[690,760,810,880,970]]}]}
                """)),
            ("candlestick", Chart("""
                {"title":{"text":"日成交额"},"tooltip":{"trigger":"axis"},"xAxis":{"type":"category","data":["12-01","12-02","12-03","12-04","12-05","12-06"]},
                 "yAxis":{"type":"value","scale":true},
                 "series":[{"type":"candlestick","data":[[20,34,10,38],[40,35,30,50],[31,38,33,44],[38,15,5,42],[15,28,12,30],[28,36,26,40]]}]}
                """)),
            ("gauge", Chart("""
                {"title":{"text":"连接池使用率"},"series":[{"type":"gauge","detail":{"formatter":"{value}%"},"data":[{"name":"使用率","value":68}]}]}
                """)),
            ("bar3d", Bar3D()),
            ("scatter3d", Scatter3D()),
            ("surface", Surface()),
        };
        return list;
    }

    public static List<(string Name, string Code)> Mermaid() => new()
    {
        ("flowchart", """
            flowchart LR
              A([用户下单]) --> B{库存充足?}
              B -- 是 --> C[扣减库存]
              B -- 否 --> D[/通知补货/]
              C --> E((支付))
              E --> F{{发货}}
              D -.-> B
              F ==> G[完成]
              subgraph 仓库
                C
                F
              end
            """),
        ("sequence", """
            sequenceDiagram
              participant U as 用户
              participant A as Lemi
              participant D as 数据库
              U->>A: 执行查询
              activate A
              A->>D: SELECT * FROM orders
              D-->>A: 2,500 行
              alt 结果很大
                A-->>U: 先返回 500 行
              else 结果较小
                A-->>U: 全部返回
              end
              loop 每 60 秒
                A->>D: 健康检查
              end
              Note over A,D: 经 SSH 隧道
              deactivate A
            """),
        ("er", """
            erDiagram
              CUSTOMERS ||--o{ ORDERS : places
              ORDERS ||--|{ ORDER_ITEMS : contains
              PRODUCTS ||--o{ ORDER_ITEMS : "ordered in"
              CUSTOMERS {
                int id PK
                string name
                string email
              }
              ORDERS {
                int id PK
                int customer_id FK
                string status
              }
            """),
        ("class", """
            classDiagram
              class Driver {
                +Open(ctx) Conn
                +Info() DriverInfo
              }
              class MySQL
              class SQLite
              Driver <|-- MySQL
              Driver <|-- SQLite
              Conn "1" --> "*" Session : opens
            """),
        ("state", """
            stateDiagram-v2
              [*] --> 待支付
              待支付 --> 已支付 : 支付成功
              待支付 --> 已取消 : 超时
              已支付 --> 已发货
              已发货 --> 已完成
              已支付 --> 已退款 : 申请退款
              已完成 --> [*]
            """),
        ("pie", """
            pie title 连接类型
              "MySQL" : 42
              "PostgreSQL" : 25
              "SQLite" : 18
              "Redis" : 15
            """),
        ("gantt", """
            gantt
              title 发布计划
              dateFormat YYYY-MM-DD
              section 内核
              公共核心 :done, a1, 2026-11-20, 8d
              渲染引擎 :active, a2, 2026-11-26, 10d
              section 客户端
              Windows :b1, 2026-11-24, 12d
              macOS :b2, 2026-11-24, 12d
            """),
    };

    /// <summary>Markdown 样例：标题、强调、删除线、任务列表、有序列表、引用、表格、代码块、Mermaid 与三种 lemi 引用块</summary>
    public static string Markdown(string chartId, string resultId, string diagramId) => """
        # 示例报告

        本月订单 **2,500** 笔，比上月增长 *8.2%*。~~旧口径~~已停用，详见 `monthly_revenue` 视图与 [文档](https://github.com/LemonITCN/lemi)。

        ## 要点

        - [x] 支付成功率回升
        - [ ] 退款率仍偏高
        1. 华东贡献最大
        2. 西南增长最快

        > 数据截至 2026-12-01，来自示例库。

        | 状态 | 订单数 | 占比 |
        |---|---:|---:|
        | completed | 1,048 | 41.9% |
        | shipped | 735 | 29.4% |

        ```sql
        SELECT status, COUNT(*) AS n FROM orders GROUP BY status ORDER BY n DESC;
        ```

        ```mermaid
        flowchart LR
          A[下单] --> B[支付] --> C[发货]
        ```

        ```lemi-chart
        @CHART
        ```

        ```lemi-table
        @RESULT
        ```

        ```lemi-diagram
        @DIAGRAM
        ```
        """.Replace("@CHART", chartId).Replace("@RESULT", resultId).Replace("@DIAGRAM", diagramId);

    private static JObj Chart(string option, bool gl = false) =>
        Json.O("kind", "echarts", "gl", gl, "option", Json.Parse(option) as JObj ?? new JObj());

    private static string Pie(string title, string shape) => """
        {"title":{"text":"@T"},"legend":{"orient":"vertical","left":"left"},"tooltip":{"trigger":"item"},
         "series":[{"type":"pie",@S,"label":{"show":true},
                    "data":[{"name":"已完成","value":1048},{"name":"已发货","value":735},{"name":"已支付","value":580},{"name":"待支付","value":484},{"name":"已取消","value":300}]}]}
        """.Replace("@T", title).Replace("@S", shape);

    private static JObj Heatmap()
    {
        var c = Chart("""
            {"title":{"text":"下单时段"},"tooltip":{},
             "xAxis":{"type":"category","data":["0时","3时","6时","9时","12时","15时","18时","21时"]},
             "yAxis":{"type":"category","data":["周一","周二","周三","周四","周五","周六","周日"]},
             "visualMap":{"min":0,"max":10,"calculable":true,"orient":"horizontal","left":"center","bottom":0},
             "series":[{"type":"heatmap","label":{"show":true},"data":[]}]}
            """);
        var data = new JArr();
        for (var y = 0; y < 7; y++)
            for (var x = 0; x < 8; x++)
                data.Add(Json.A(x, y, (x * 3 + y * 5) % 11));
        SeriesOf(c)["data"] = data;
        return c;
    }

    private static JObj Bar3D()
    {
        var c = Chart("""
            {"title":{"text":"区域 × 季度销量"},"tooltip":{},
             "visualMap":{"max":20,"inRange":{"color":["#313695","#4575b4","#74add1","#fdae61","#f46d43","#d73027"]}},
             "xAxis3D":{"type":"category","data":["华东","华北","华南","西南"]},"yAxis3D":{"type":"category","data":["Q1","Q2","Q3","Q4"]},"zAxis3D":{"type":"value"},
             "grid3D":{"boxWidth":120,"boxDepth":80},"series":[{"type":"bar3D","shading":"lambert","data":[]}]}
            """, gl: true);
        var data = new JArr();
        for (var x = 0; x < 4; x++)
            for (var y = 0; y < 4; y++)
                data.Add(Json.A(x, y, 3 + (x * 7 + y * 5) % 17));
        SeriesOf(c)["data"] = data;
        return c;
    }

    private static JObj Scatter3D()
    {
        var c = Chart("""
            {"title":{"text":"客户分群"},"tooltip":{},"xAxis3D":{"type":"value","name":"频次"},"yAxis3D":{"type":"value","name":"金额"},"zAxis3D":{"type":"value","name":"时长"},
             "grid3D":{},"series":[{"type":"scatter3D","symbolSize":8,"data":[]}]}
            """, gl: true);
        var data = new JArr();
        for (var i = 0; i < 60; i++)
        {
            var a = i * 0.37;
            data.Add(Json.A(Math.Round(5 + 4 * Math.Cos(a) + i % 7, 2), Math.Round(5 + 4 * Math.Sin(a) + i % 5, 2), Math.Round(i * 0.25, 2)));
        }
        SeriesOf(c)["data"] = data;
        return c;
    }

    private static JObj Surface()
    {
        var c = Chart("""
            {"title":{"text":"负载曲面"},"tooltip":{},"xAxis3D":{"type":"value"},"yAxis3D":{"type":"value"},"zAxis3D":{"type":"value"},
             "grid3D":{},"visualMap":{"show":false,"min":-1,"max":1,"inRange":{"color":["#313695","#74add1","#ffffbf","#f46d43","#a50026"]}},
             "series":[{"type":"surface","data":[]}]}
            """, gl: true);
        var data = new JArr();
        for (var yi = 0; yi <= 12; yi++)
            for (var xi = 0; xi <= 12; xi++)
            {
                double x = -3 + xi * 0.5, y = -3 + yi * 0.5;
                data.Add(Json.A(x, y, Math.Round(Math.Sin(x) * Math.Cos(y), 4)));
            }
        SeriesOf(c)["data"] = data;
        return c;
    }

    private static JObj SeriesOf(JObj chart) => chart.ObjOrEmpty("option").ArrOrEmpty("series").Objs().First();
}
