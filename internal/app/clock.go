package app

import (
	"net/http"
	"net/url"
	"time"
	_ "time/tzdata" // the host may not ship time zone data
)

// zoneCookie carries the browser's time zone name, set by static/js/dates.js.
const zoneCookie = "tz"

// rememberZone keeps the time zone the user's browser last reported. It lives in
// memory because every signed-in browser request brings the cookie again.
func (s *DBStore) rememberZone(username string, r *http.Request) {
	c, err := r.Cookie(zoneCookie)
	if err != nil {
		return
	}
	name, err := url.QueryUnescape(c.Value)
	if err != nil || name == "" || name == "Local" || len(name) > 64 {
		return
	}
	if old, ok := s.zones.Load(username); ok && old.(*time.Location).String() == name {
		return
	}
	if loc, err := time.LoadLocation(name); err == nil {
		s.zones.Store(username, loc)
	}
}

// now is the date and time on the user's own clock. Records keep calendar dates
// in time.Local, so the user's clock reading is expressed there too: 00:30 on the
// 24th in Lagos stays the 24th on a server running in UTC. Use time.Now for
// anything that measures elapsed time, such as sessions.
func (s *DBStore) now(username string) time.Time {
	loc, ok := s.zones.Load(username)
	if !ok {
		return time.Now()
	}
	return wallClock(time.Now(), loc.(*time.Location))
}

func wallClock(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
}

// calendarDays counts the days from a to b, both included.
func calendarDays(a, b time.Time) int {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	return int(day(b).Sub(day(a)).Hours()/24) + 1
}
