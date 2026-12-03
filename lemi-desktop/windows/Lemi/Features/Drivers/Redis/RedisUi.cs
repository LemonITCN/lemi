namespace Lemi;

/// <summary>
/// Redis（网页版 src/drivers/redis）：键视图与按类型的编辑、新建键、按模式删除、清空库、大键分析与慢日志面板、库显示名。
/// 接入：Register 里调 DriverUi.Register("redis", spec) 与 DriverUi.RegisterLanguage(…)（docs/drivers.md §11.1）。
/// </summary>
internal static class RedisUi
{
    public static void Register()
    {
    }
}
