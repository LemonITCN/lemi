namespace Lemi;

/// <summary>
/// PostgreSQL（网页版 src/drivers/postgres）：设计器的 PG 字段在 Features/Designer；这里登记 PG 专属的界面（如有）。
/// 接入：Register 里调 DriverUi.Register("postgres", spec) 与 DriverUi.RegisterLanguage(…)（docs/drivers.md §11.1）。
/// </summary>
internal static class PostgresUi
{
    public static void Register()
    {
    }
}
