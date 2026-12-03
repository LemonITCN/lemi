using System.Globalization;
using System.Text.RegularExpressions;

namespace Lemi;

/// <summary>
/// 定时任务的计划（与服务端 sched.Spec 同构，网页版 agent-tasks/schedule.ts）：kind 为 hourly / daily / weekly / monthly / cron / manual，
/// 只把当前类型需要的字段交给服务端；描述按界面语言生成（tasks.desc.*）。时区用 IANA 名称（服务端按 Go 的时区库解析），留空为服务器时区。
/// </summary>
internal sealed class AgentTaskSpec
{
    public static readonly string[] Kinds = { "daily", "weekly", "monthly", "hourly", "cron", "manual" };

    public string Kind = "daily";
    public int Minute;
    public string Time = "09:00";
    public List<int> Weekdays = new() { 1 };
    public int Day = 1;
    public string Cron = "0 9 * * 1-5";
    public string Timezone = "";

    /// <summary>新任务的默认计划：每天 09:00，时区取本机（对得上 IANA 名称时）</summary>
    public static AgentTaskSpec Default() => new() { Timezone = AgentTaskZones.Local() };

    /// <summary>已有任务的计划叠在默认值上（同网页版 {...defaultSpec(), ...tk.schedule}）</summary>
    public static AgentTaskSpec From(JObj? s)
    {
        var d = Default();
        if (s == null) return d;
        if (s.Str("kind").Length > 0) d.Kind = s.Str("kind");
        if (s.Has("minute")) d.Minute = s.Int("minute");
        if (s.Str("time").Length > 0) d.Time = s.Str("time");
        if (s.Arr("weekdays") is { } wd) d.Weekdays = wd.Select(x => (int)Json.AsNumber(x)).ToList();
        if (s.Has("day")) d.Day = Math.Max(1, s.Int("day", 1));
        if (s.Str("cron").Length > 0) d.Cron = s.Str("cron");
        d.Timezone = s.Str("timezone");
        return d;
    }

    public AgentTaskSpec Copy() => new() { Kind = Kind, Minute = Minute, Time = Time, Weekdays = Weekdays.ToList(), Day = Day, Cron = Cron, Timezone = Timezone };

    /// <summary>只留当前类型需要的字段（同网页版 cleanSpec）</summary>
    public JObj Clean()
    {
        var o = Json.O("kind", Kind);
        if (Kind != "manual" && Timezone.Length > 0) o["timezone"] = Timezone;
        if (Kind == "hourly") o["minute"] = Math.Max(0, Math.Min(59, Minute));
        if (Kind is "daily" or "weekly" or "monthly") o["time"] = NormalizeTime(Time);
        if (Kind == "weekly") o["weekdays"] = Json.A(Weekdays.Distinct().OrderBy(x => x));
        if (Kind == "monthly") o["day"] = Math.Max(1, Math.Min(31, Day));
        if (Kind == "cron") o["cron"] = Cron.Trim();
        return o;
    }

    private static readonly Regex TimeRe = new(@"^\s*(\d{1,2})\s*[:：]\s*(\d{1,2})\s*$", RegexOptions.Compiled);

    /// <summary>「9:5」规整成「09:05」；认不出时原样交给服务端校验</summary>
    public static string NormalizeTime(string t)
    {
        var m = TimeRe.Match(t ?? "");
        if (!m.Success) return string.IsNullOrWhiteSpace(t) ? "09:00" : t!.Trim();
        var h = int.Parse(m.Groups[1].Value, CultureInfo.InvariantCulture);
        var mi = int.Parse(m.Groups[2].Value, CultureInfo.InvariantCulture);
        if (h > 23 || mi > 59) return t!.Trim();
        return h.ToString("00", CultureInfo.InvariantCulture) + ":" + mi.ToString("00", CultureInfo.InvariantCulture);
    }

    public static string Weekday(int n) => L.T("tasks.wd." + ((n % 7 + 7) % 7));

    /// <summary>计划的文字描述（同网页版 describe）</summary>
    public static string Describe(JObj? s)
    {
        if (s == null) return "";
        var kind = s.Str("kind");
        switch (kind)
        {
            case "manual": return L.T("tasks.desc.manual");
            case "hourly": return L.T("tasks.desc.hourly", "m", s.Int("minute").ToString("00", CultureInfo.InvariantCulture));
            case "daily": return L.T("tasks.desc.daily", "t", s.Str("time"));
            case "weekly":
            {
                var days = (s.Arr("weekdays") ?? new JArr()).Select(x => (int)Json.AsNumber(x)).OrderBy(x => x).Select(Weekday);
                return L.T("tasks.desc.weekly", "d", string.Join(L.IsZh ? "、" : ", ", days), "t", s.Str("time"));
            }
            case "monthly": return L.T("tasks.desc.monthly", "d", s.Int("day", 1), "t", s.Str("time"));
            case "cron": return L.T("tasks.desc.cron", "c", s.Str("cron"));
        }
        return s.Str("kind");
    }
}

/// <summary>
/// 时区：下拉框里的常用 IANA 时区（网页版用浏览器的 Intl 时区表；.NET Framework 只有 Windows 时区 ID），
/// 以及 Windows 时区 ID → IANA 名称的对照（CLDR windowsZones 的常用部分），用来给新任务预填本机时区。
/// </summary>
internal static class AgentTaskZones
{
    public static readonly string[] Common =
    {
        "UTC",
        "Africa/Cairo", "Africa/Johannesburg", "Africa/Lagos", "Africa/Nairobi",
        "America/Anchorage", "America/Argentina/Buenos_Aires", "America/Bogota", "America/Chicago", "America/Denver", "America/Halifax", "America/Los_Angeles",
        "America/Mexico_City", "America/New_York", "America/Phoenix", "America/Santiago", "America/Sao_Paulo", "America/St_Johns", "America/Toronto", "America/Vancouver",
        "Asia/Bangkok", "Asia/Dhaka", "Asia/Dubai", "Asia/Ho_Chi_Minh", "Asia/Hong_Kong", "Asia/Jakarta", "Asia/Jerusalem", "Asia/Karachi", "Asia/Kathmandu",
        "Asia/Kolkata", "Asia/Kuala_Lumpur", "Asia/Macau", "Asia/Manila", "Asia/Riyadh", "Asia/Seoul", "Asia/Shanghai", "Asia/Singapore", "Asia/Taipei",
        "Asia/Tashkent", "Asia/Tehran", "Asia/Tokyo", "Asia/Ulaanbaatar", "Asia/Urumqi", "Asia/Vladivostok", "Asia/Yangon", "Asia/Yekaterinburg",
        "Atlantic/Azores", "Atlantic/Reykjavik",
        "Australia/Adelaide", "Australia/Brisbane", "Australia/Darwin", "Australia/Perth", "Australia/Sydney",
        "Europe/Amsterdam", "Europe/Athens", "Europe/Berlin", "Europe/Brussels", "Europe/Bucharest", "Europe/Budapest", "Europe/Dublin", "Europe/Helsinki",
        "Europe/Istanbul", "Europe/Lisbon", "Europe/London", "Europe/Madrid", "Europe/Moscow", "Europe/Paris", "Europe/Prague", "Europe/Rome", "Europe/Stockholm",
        "Europe/Vienna", "Europe/Warsaw", "Europe/Zurich",
        "Pacific/Auckland", "Pacific/Fiji", "Pacific/Guam", "Pacific/Honolulu",
    };

    private static readonly Dictionary<string, string> FromWindows = new(StringComparer.OrdinalIgnoreCase)
    {
        ["UTC"] = "UTC", ["China Standard Time"] = "Asia/Shanghai", ["Taipei Standard Time"] = "Asia/Taipei", ["Tokyo Standard Time"] = "Asia/Tokyo",
        ["Korea Standard Time"] = "Asia/Seoul", ["Singapore Standard Time"] = "Asia/Singapore", ["SE Asia Standard Time"] = "Asia/Bangkok",
        ["India Standard Time"] = "Asia/Kolkata", ["Arabian Standard Time"] = "Asia/Dubai", ["Arab Standard Time"] = "Asia/Riyadh",
        ["Israel Standard Time"] = "Asia/Jerusalem", ["Iran Standard Time"] = "Asia/Tehran", ["Pakistan Standard Time"] = "Asia/Karachi",
        ["Bangladesh Standard Time"] = "Asia/Dhaka", ["Nepal Standard Time"] = "Asia/Kathmandu", ["Myanmar Standard Time"] = "Asia/Yangon",
        ["Ulaanbaatar Standard Time"] = "Asia/Ulaanbaatar", ["West Asia Standard Time"] = "Asia/Tashkent", ["Ekaterinburg Standard Time"] = "Asia/Yekaterinburg",
        ["Vladivostok Standard Time"] = "Asia/Vladivostok", ["Russian Standard Time"] = "Europe/Moscow", ["GMT Standard Time"] = "Europe/London",
        ["Greenwich Standard Time"] = "Atlantic/Reykjavik", ["W. Europe Standard Time"] = "Europe/Berlin", ["Romance Standard Time"] = "Europe/Paris",
        ["Central Europe Standard Time"] = "Europe/Budapest", ["Central European Standard Time"] = "Europe/Warsaw", ["GTB Standard Time"] = "Europe/Bucharest",
        ["Turkey Standard Time"] = "Europe/Istanbul", ["South Africa Standard Time"] = "Africa/Johannesburg", ["Egypt Standard Time"] = "Africa/Cairo",
        ["E. Africa Standard Time"] = "Africa/Nairobi", ["W. Central Africa Standard Time"] = "Africa/Lagos", ["Azores Standard Time"] = "Atlantic/Azores",
        ["Eastern Standard Time"] = "America/New_York", ["Central Standard Time"] = "America/Chicago", ["Mountain Standard Time"] = "America/Denver",
        ["US Mountain Standard Time"] = "America/Phoenix", ["Pacific Standard Time"] = "America/Los_Angeles", ["Alaskan Standard Time"] = "America/Anchorage",
        ["Hawaiian Standard Time"] = "Pacific/Honolulu", ["Atlantic Standard Time"] = "America/Halifax", ["Newfoundland Standard Time"] = "America/St_Johns",
        ["Central Standard Time (Mexico)"] = "America/Mexico_City", ["SA Pacific Standard Time"] = "America/Bogota", ["E. South America Standard Time"] = "America/Sao_Paulo",
        ["Argentina Standard Time"] = "America/Argentina/Buenos_Aires", ["Pacific SA Standard Time"] = "America/Santiago",
        ["AUS Eastern Standard Time"] = "Australia/Sydney", ["E. Australia Standard Time"] = "Australia/Brisbane", ["Cen. Australia Standard Time"] = "Australia/Adelaide",
        ["AUS Central Standard Time"] = "Australia/Darwin", ["W. Australia Standard Time"] = "Australia/Perth", ["New Zealand Standard Time"] = "Pacific/Auckland",
        ["Fiji Standard Time"] = "Pacific/Fiji",
    };

    /// <summary>本机时区的 IANA 名称；对不上时为空（即服务器时区）</summary>
    public static string Local()
    {
        try { return FromWindows.TryGetValue(TimeZoneInfo.Local.Id, out var z) ? z : ""; }
        catch { return ""; }
    }
}
