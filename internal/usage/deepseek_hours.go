package usage

import "time"

// The holiday notices give inclusive dates. DeepSeek specifies UTC hours and
// excludes weekends in full, including weekends designated as make-up workdays.
// https://www.beijing.gov.cn/zhengce/zhengcefagui/202511/t20251104_4258873.html
// https://www.dxh.gov.cn/ZWGK/zc_zwgk/ZFWJ/TZGG/202611/t20261106_2875104.shtml
var deepSeekHolidays = map[int][]struct {
	month       time.Month
	first, last int
}{
	2026: {
		{time.January, 1, 3}, {time.February, 15, 23}, {time.April, 4, 6},
		{time.May, 1, 5}, {time.June, 19, 21}, {time.September, 25, 27},
		{time.October, 1, 7},
	},
	2027: {
		{time.January, 1, 3}, {time.February, 5, 13}, {time.April, 3, 5},
		{time.May, 1, 5}, {time.June, 9, 9}, {time.September, 15, 15},
		{time.October, 1, 7},
	},
}

func deepSeekHoliday(at time.Time) bool {
	year, month, day := at.Date()
	for _, holiday := range deepSeekHolidays[year] {
		if month == holiday.month && day >= holiday.first && day <= holiday.last {
			return true
		}
	}
	return false
}
