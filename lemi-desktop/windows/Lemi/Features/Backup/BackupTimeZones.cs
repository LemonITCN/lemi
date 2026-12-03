namespace Lemi;

/// <summary>
/// 计划编辑的时区（网页版 agent-tasks/schedule.ts 的 timezones()）：IANA 时区清单与浏览器 Intl.supportedValuesOf('timeZone') 相同，
/// 新建计划默认取本机时区。.NET Framework 只有 Windows 时区 ID，这里按 CLDR windowsZones.xml（001 区域）换成 IANA 名称。
/// 数据由脚本生成（浏览器时区清单 + CLDR 对照），不要手改。
/// </summary>
internal static class BackupTimeZones
{
    private const string ZoneText =
        "Africa/Abidjan Africa/Accra Africa/Addis_Ababa Africa/Algiers Africa/Asmera Africa/Bamako Africa/Bangui Africa/Banjul Africa/Bissau Africa/Blantyre " +
        "Africa/Brazzaville Africa/Bujumbura Africa/Cairo Africa/Casablanca Africa/Ceuta Africa/Conakry Africa/Dakar Africa/Dar_es_Salaam Africa/Djibouti " +
        "Africa/Douala Africa/El_Aaiun Africa/Freetown Africa/Gaborone Africa/Harare Africa/Johannesburg Africa/Juba Africa/Kampala Africa/Khartoum " +
        "Africa/Kigali Africa/Kinshasa Africa/Lagos Africa/Libreville Africa/Lome Africa/Luanda Africa/Lubumbashi Africa/Lusaka Africa/Malabo Africa/Maputo " +
        "Africa/Maseru Africa/Mbabane Africa/Mogadishu Africa/Monrovia Africa/Nairobi Africa/Ndjamena Africa/Niamey Africa/Nouakchott Africa/Ouagadougou " +
        "Africa/Porto-Novo Africa/Sao_Tome Africa/Tripoli Africa/Tunis Africa/Windhoek America/Adak America/Anchorage America/Anguilla America/Antigua " +
        "America/Araguaina America/Argentina/La_Rioja America/Argentina/Rio_Gallegos America/Argentina/Salta America/Argentina/San_Juan " +
        "America/Argentina/San_Luis America/Argentina/Tucuman America/Argentina/Ushuaia America/Aruba America/Asuncion America/Bahia America/Bahia_Banderas " +
        "America/Barbados America/Belem America/Belize America/Blanc-Sablon America/Boa_Vista America/Bogota America/Boise America/Buenos_Aires " +
        "America/Cambridge_Bay America/Campo_Grande America/Cancun America/Caracas America/Catamarca America/Cayenne America/Cayman America/Chicago " +
        "America/Chihuahua America/Ciudad_Juarez America/Coral_Harbour America/Cordoba America/Costa_Rica America/Coyhaique America/Creston America/Cuiaba " +
        "America/Curacao America/Danmarkshavn America/Dawson America/Dawson_Creek America/Denver America/Detroit America/Dominica America/Edmonton " +
        "America/Eirunepe America/El_Salvador America/Fort_Nelson America/Fortaleza America/Glace_Bay America/Godthab America/Goose_Bay America/Grand_Turk " +
        "America/Grenada America/Guadeloupe America/Guatemala America/Guayaquil America/Guyana America/Halifax America/Havana America/Hermosillo " +
        "America/Indiana/Knox America/Indiana/Marengo America/Indiana/Petersburg America/Indiana/Tell_City America/Indiana/Vevay America/Indiana/Vincennes " +
        "America/Indiana/Winamac America/Indianapolis America/Inuvik America/Iqaluit America/Jamaica America/Jujuy America/Juneau America/Kentucky/Monticello " +
        "America/Kralendijk America/La_Paz America/Lima America/Los_Angeles America/Louisville America/Lower_Princes America/Maceio America/Managua " +
        "America/Manaus America/Marigot America/Martinique America/Matamoros America/Mazatlan America/Mendoza America/Menominee America/Merida " +
        "America/Metlakatla America/Mexico_City America/Miquelon America/Moncton America/Monterrey America/Montevideo America/Montserrat America/Nassau " +
        "America/New_York America/Nome America/Noronha America/North_Dakota/Beulah America/North_Dakota/Center America/North_Dakota/New_Salem America/Ojinaga " +
        "America/Panama America/Paramaribo America/Phoenix America/Port-au-Prince America/Port_of_Spain America/Porto_Velho America/Puerto_Rico " +
        "America/Punta_Arenas America/Rankin_Inlet America/Recife America/Regina America/Resolute America/Rio_Branco America/Santarem America/Santiago " +
        "America/Santo_Domingo America/Sao_Paulo America/Scoresbysund America/Sitka America/St_Barthelemy America/St_Johns America/St_Kitts America/St_Lucia " +
        "America/St_Thomas America/St_Vincent America/Swift_Current America/Tegucigalpa America/Thule America/Tijuana America/Toronto America/Tortola " +
        "America/Vancouver America/Whitehorse America/Winnipeg America/Yakutat Antarctica/Casey Antarctica/Davis Antarctica/DumontDUrville " +
        "Antarctica/Macquarie Antarctica/Mawson Antarctica/McMurdo Antarctica/Palmer Antarctica/Rothera Antarctica/Syowa Antarctica/Troll Antarctica/Vostok " +
        "Arctic/Longyearbyen Asia/Aden Asia/Almaty Asia/Amman Asia/Anadyr Asia/Aqtau Asia/Aqtobe Asia/Ashgabat Asia/Atyrau Asia/Baghdad Asia/Bahrain Asia/Baku " +
        "Asia/Bangkok Asia/Barnaul Asia/Beirut Asia/Bishkek Asia/Brunei Asia/Calcutta Asia/Chita Asia/Colombo Asia/Damascus Asia/Dhaka Asia/Dili Asia/Dubai " +
        "Asia/Dushanbe Asia/Famagusta Asia/Gaza Asia/Hebron Asia/Hong_Kong Asia/Hovd Asia/Irkutsk Asia/Jakarta Asia/Jayapura Asia/Jerusalem Asia/Kabul " +
        "Asia/Kamchatka Asia/Karachi Asia/Katmandu Asia/Khandyga Asia/Krasnoyarsk Asia/Kuala_Lumpur Asia/Kuching Asia/Kuwait Asia/Macau Asia/Magadan " +
        "Asia/Makassar Asia/Manila Asia/Muscat Asia/Nicosia Asia/Novokuznetsk Asia/Novosibirsk Asia/Omsk Asia/Oral Asia/Phnom_Penh Asia/Pontianak " +
        "Asia/Pyongyang Asia/Qatar Asia/Qostanay Asia/Qyzylorda Asia/Rangoon Asia/Riyadh Asia/Saigon Asia/Sakhalin Asia/Samarkand Asia/Seoul Asia/Shanghai " +
        "Asia/Singapore Asia/Srednekolymsk Asia/Taipei Asia/Tashkent Asia/Tbilisi Asia/Tehran Asia/Thimphu Asia/Tokyo Asia/Tomsk Asia/Ulaanbaatar Asia/Urumqi " +
        "Asia/Ust-Nera Asia/Vientiane Asia/Vladivostok Asia/Yakutsk Asia/Yekaterinburg Asia/Yerevan Atlantic/Azores Atlantic/Bermuda Atlantic/Canary " +
        "Atlantic/Cape_Verde Atlantic/Faeroe Atlantic/Madeira Atlantic/Reykjavik Atlantic/South_Georgia Atlantic/St_Helena Atlantic/Stanley Australia/Adelaide " +
        "Australia/Brisbane Australia/Broken_Hill Australia/Darwin Australia/Eucla Australia/Hobart Australia/Lindeman Australia/Lord_Howe Australia/Melbourne " +
        "Australia/Perth Australia/Sydney Europe/Amsterdam Europe/Andorra Europe/Astrakhan Europe/Athens Europe/Belgrade Europe/Berlin Europe/Bratislava " +
        "Europe/Brussels Europe/Bucharest Europe/Budapest Europe/Busingen Europe/Chisinau Europe/Copenhagen Europe/Dublin Europe/Gibraltar Europe/Guernsey " +
        "Europe/Helsinki Europe/Isle_of_Man Europe/Istanbul Europe/Jersey Europe/Kaliningrad Europe/Kiev Europe/Kirov Europe/Lisbon Europe/Ljubljana " +
        "Europe/London Europe/Luxembourg Europe/Madrid Europe/Malta Europe/Mariehamn Europe/Minsk Europe/Monaco Europe/Moscow Europe/Oslo Europe/Paris " +
        "Europe/Podgorica Europe/Prague Europe/Riga Europe/Rome Europe/Samara Europe/San_Marino Europe/Sarajevo Europe/Saratov Europe/Simferopol Europe/Skopje " +
        "Europe/Sofia Europe/Stockholm Europe/Tallinn Europe/Tirane Europe/Ulyanovsk Europe/Vaduz Europe/Vatican Europe/Vienna Europe/Vilnius Europe/Volgograd " +
        "Europe/Warsaw Europe/Zagreb Europe/Zurich Indian/Antananarivo Indian/Chagos Indian/Christmas Indian/Cocos Indian/Comoro Indian/Kerguelen Indian/Mahe " +
        "Indian/Maldives Indian/Mauritius Indian/Mayotte Indian/Reunion Pacific/Apia Pacific/Auckland Pacific/Bougainville Pacific/Chatham Pacific/Easter " +
        "Pacific/Efate Pacific/Enderbury Pacific/Fakaofo Pacific/Fiji Pacific/Funafuti Pacific/Galapagos Pacific/Gambier Pacific/Guadalcanal Pacific/Guam " +
        "Pacific/Honolulu Pacific/Kiritimati Pacific/Kosrae Pacific/Kwajalein Pacific/Majuro Pacific/Marquesas Pacific/Midway Pacific/Nauru Pacific/Niue " +
        "Pacific/Norfolk Pacific/Noumea Pacific/Pago_Pago Pacific/Palau Pacific/Pitcairn Pacific/Ponape Pacific/Port_Moresby Pacific/Rarotonga Pacific/Saipan " +
        "Pacific/Tahiti Pacific/Tarawa Pacific/Tongatapu Pacific/Truk Pacific/Wake Pacific/Wallis ";

    // Windows 时区 ID（空格写成下划线）= IANA 名称
    private const string WindowsText =
        "Egypt_Standard_Time=Africa/Cairo Morocco_Standard_Time=Africa/Casablanca South_Africa_Standard_Time=Africa/Johannesburg " +
        "South_Sudan_Standard_Time=Africa/Juba Sudan_Standard_Time=Africa/Khartoum W._Central_Africa_Standard_Time=Africa/Lagos " +
        "E._Africa_Standard_Time=Africa/Nairobi Sao_Tome_Standard_Time=Africa/Sao_Tome Libya_Standard_Time=Africa/Tripoli " +
        "Namibia_Standard_Time=Africa/Windhoek Aleutian_Standard_Time=America/Adak Alaskan_Standard_Time=America/Anchorage " +
        "Tocantins_Standard_Time=America/Araguaina Paraguay_Standard_Time=America/Asuncion Bahia_Standard_Time=America/Bahia " +
        "SA_Pacific_Standard_Time=America/Bogota Argentina_Standard_Time=America/Buenos_Aires Eastern_Standard_Time_(Mexico)=America/Cancun " +
        "Venezuela_Standard_Time=America/Caracas SA_Eastern_Standard_Time=America/Cayenne Central_Standard_Time=America/Chicago " +
        "Central_Brazilian_Standard_Time=America/Cuiaba Mountain_Standard_Time=America/Denver Greenland_Standard_Time=America/Godthab " +
        "Turks_And_Caicos_Standard_Time=America/Grand_Turk Central_America_Standard_Time=America/Guatemala Atlantic_Standard_Time=America/Halifax " +
        "Cuba_Standard_Time=America/Havana US_Eastern_Standard_Time=America/Indianapolis SA_Western_Standard_Time=America/La_Paz " +
        "Pacific_Standard_Time=America/Los_Angeles Mountain_Standard_Time_(Mexico)=America/Mazatlan Central_Standard_Time_(Mexico)=America/Mexico_City " +
        "Saint_Pierre_Standard_Time=America/Miquelon Montevideo_Standard_Time=America/Montevideo Eastern_Standard_Time=America/New_York " +
        "US_Mountain_Standard_Time=America/Phoenix Haiti_Standard_Time=America/Port-au-Prince Magallanes_Standard_Time=America/Punta_Arenas " +
        "Canada_Central_Standard_Time=America/Regina Pacific_SA_Standard_Time=America/Santiago E._South_America_Standard_Time=America/Sao_Paulo " +
        "Newfoundland_Standard_Time=America/St_Johns Pacific_Standard_Time_(Mexico)=America/Tijuana Yukon_Standard_Time=America/Whitehorse " +
        "Jordan_Standard_Time=Asia/Amman Arabic_Standard_Time=Asia/Baghdad Azerbaijan_Standard_Time=Asia/Baku SE_Asia_Standard_Time=Asia/Bangkok " +
        "Altai_Standard_Time=Asia/Barnaul Middle_East_Standard_Time=Asia/Beirut Central_Asia_Standard_Time=Asia/Bishkek India_Standard_Time=Asia/Calcutta " +
        "Transbaikal_Standard_Time=Asia/Chita Sri_Lanka_Standard_Time=Asia/Colombo Syria_Standard_Time=Asia/Damascus Bangladesh_Standard_Time=Asia/Dhaka " +
        "Arabian_Standard_Time=Asia/Dubai West_Bank_Standard_Time=Asia/Hebron W._Mongolia_Standard_Time=Asia/Hovd North_Asia_East_Standard_Time=Asia/Irkutsk " +
        "Israel_Standard_Time=Asia/Jerusalem Afghanistan_Standard_Time=Asia/Kabul Russia_Time_Zone_11=Asia/Kamchatka Pakistan_Standard_Time=Asia/Karachi " +
        "Nepal_Standard_Time=Asia/Katmandu North_Asia_Standard_Time=Asia/Krasnoyarsk Magadan_Standard_Time=Asia/Magadan " +
        "N._Central_Asia_Standard_Time=Asia/Novosibirsk Omsk_Standard_Time=Asia/Omsk North_Korea_Standard_Time=Asia/Pyongyang " +
        "Qyzylorda_Standard_Time=Asia/Qyzylorda Myanmar_Standard_Time=Asia/Rangoon Arab_Standard_Time=Asia/Riyadh Sakhalin_Standard_Time=Asia/Sakhalin " +
        "Korea_Standard_Time=Asia/Seoul China_Standard_Time=Asia/Shanghai Singapore_Standard_Time=Asia/Singapore Russia_Time_Zone_10=Asia/Srednekolymsk " +
        "Taipei_Standard_Time=Asia/Taipei West_Asia_Standard_Time=Asia/Tashkent Georgian_Standard_Time=Asia/Tbilisi Iran_Standard_Time=Asia/Tehran " +
        "Tokyo_Standard_Time=Asia/Tokyo Tomsk_Standard_Time=Asia/Tomsk Ulaanbaatar_Standard_Time=Asia/Ulaanbaatar Vladivostok_Standard_Time=Asia/Vladivostok " +
        "Yakutsk_Standard_Time=Asia/Yakutsk Ekaterinburg_Standard_Time=Asia/Yekaterinburg Caucasus_Standard_Time=Asia/Yerevan " +
        "Azores_Standard_Time=Atlantic/Azores Cape_Verde_Standard_Time=Atlantic/Cape_Verde Greenwich_Standard_Time=Atlantic/Reykjavik " +
        "Cen._Australia_Standard_Time=Australia/Adelaide E._Australia_Standard_Time=Australia/Brisbane AUS_Central_Standard_Time=Australia/Darwin " +
        "Aus_Central_W._Standard_Time=Australia/Eucla Tasmania_Standard_Time=Australia/Hobart Lord_Howe_Standard_Time=Australia/Lord_Howe " +
        "W._Australia_Standard_Time=Australia/Perth AUS_Eastern_Standard_Time=Australia/Sydney UTC-11=Etc/GMT+11 Dateline_Standard_Time=Etc/GMT+12 " +
        "UTC-02=Etc/GMT+2 UTC-08=Etc/GMT+8 UTC-09=Etc/GMT+9 UTC+12=Etc/GMT-12 UTC+13=Etc/GMT-13 UTC=Etc/UTC Astrakhan_Standard_Time=Europe/Astrakhan " +
        "W._Europe_Standard_Time=Europe/Berlin GTB_Standard_Time=Europe/Bucharest Central_Europe_Standard_Time=Europe/Budapest " +
        "E._Europe_Standard_Time=Europe/Chisinau Turkey_Standard_Time=Europe/Istanbul Kaliningrad_Standard_Time=Europe/Kaliningrad " +
        "FLE_Standard_Time=Europe/Kiev GMT_Standard_Time=Europe/London Belarus_Standard_Time=Europe/Minsk Russian_Standard_Time=Europe/Moscow " +
        "Romance_Standard_Time=Europe/Paris Russia_Time_Zone_3=Europe/Samara Saratov_Standard_Time=Europe/Saratov Volgograd_Standard_Time=Europe/Volgograd " +
        "Central_European_Standard_Time=Europe/Warsaw Mauritius_Standard_Time=Indian/Mauritius Samoa_Standard_Time=Pacific/Apia " +
        "New_Zealand_Standard_Time=Pacific/Auckland Bougainville_Standard_Time=Pacific/Bougainville Chatham_Islands_Standard_Time=Pacific/Chatham " +
        "Easter_Island_Standard_Time=Pacific/Easter Fiji_Standard_Time=Pacific/Fiji Central_Pacific_Standard_Time=Pacific/Guadalcanal " +
        "Hawaiian_Standard_Time=Pacific/Honolulu Line_Islands_Standard_Time=Pacific/Kiritimati Marquesas_Standard_Time=Pacific/Marquesas " +
        "Norfolk_Standard_Time=Pacific/Norfolk West_Pacific_Standard_Time=Pacific/Port_Moresby Tonga_Standard_Time=Pacific/Tongatapu ";

    private static List<string>? zones;
    private static Dictionary<string, string>? windows;

    /// <summary>可选的时区（UTC 放在最前面）</summary>
    public static List<string> All => zones ??= new[] { "UTC" }.Concat(ZoneText.Split(new[] { ' ' }, StringSplitOptions.RemoveEmptyEntries)).ToList();

    /// <summary>本机时区的 IANA 名称；对照表里没有时为空串（表示用服务器时区）</summary>
    public static string Local()
    {
        try
        {
            windows ??= WindowsText.Split(new[] { ' ' }, StringSplitOptions.RemoveEmptyEntries).Select(x => x.Split('='))
                .Where(x => x.Length == 2).ToDictionary(x => x[0].Replace('_', ' '), x => x[1], StringComparer.OrdinalIgnoreCase);
            return windows.TryGetValue(TimeZoneInfo.Local.Id, out var iana) ? iana : "";
        }
        catch { return ""; }
    }
}
