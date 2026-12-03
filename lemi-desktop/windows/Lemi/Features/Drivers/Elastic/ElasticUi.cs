namespace Lemi;

/// <summary>
/// Elasticsearch（网页版 src/drivers/elasticsearch）：索引结构页（映射、设置、别名、模板）、新建索引 / 模板、整篇 _source 编辑。
/// 接入：Register 里调 DriverUi.Register("elasticsearch", spec) 与 DriverUi.RegisterLanguage(…)（docs/drivers.md §11.1）。
/// </summary>
internal static class ElasticUi
{
    public static void Register()
    {
    }
}
