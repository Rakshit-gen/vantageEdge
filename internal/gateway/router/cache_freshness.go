package router

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// cacheFreshness applies the route's cap and the origin's shared-cache
// freshness lifetime. Unknown or invalid age data bypasses insertion.
func cacheFreshness(header http.Header, limit time.Duration, requested, received time.Time) (remaining, age time.Duration) {
	if limit <= 0 {
		return 0, 0
	}
	if len(header.Values("Age")) > 1 || len(header.Values("Date")) > 1 {
		return 0, 0
	}
	if raw := header.Get("Age"); raw != "" {
		n, ok := cacheSeconds(raw)
		if !ok {
			return 0, 0
		}
		age = n
	}
	age += max(received.Sub(requested), 0)
	date := received
	if raw := header.Get("Date"); raw != "" {
		var err error
		date, err = http.ParseTime(raw)
		if err != nil {
			return 0, 0
		}
		age = max(age, received.Sub(date))
	}

	var maxAge, sharedAge *time.Duration
	for _, field := range header.Values("Cache-Control") {
		for _, directive := range strings.Split(field, ",") {
			name, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "max-age", "s-maxage":
				duration, ok := cacheSeconds(strings.TrimSpace(value))
				if !ok {
					return 0, 0
				}
				target := &maxAge
				if strings.EqualFold(strings.TrimSpace(name), "s-maxage") {
					target = &sharedAge
				}
				if *target != nil {
					return 0, 0
				}
				*target = &duration
			}
		}
	}
	switch {
	case sharedAge != nil:
		limit = min(limit, *sharedAge)
	case maxAge != nil:
		limit = min(limit, *maxAge)
	case len(header.Values("Expires")) > 0:
		expires, err := http.ParseTime(header.Get("Expires"))
		if err != nil || len(header.Values("Expires")) != 1 {
			return 0, 0
		}
		limit = min(limit, expires.Sub(date))
	}
	if limit <= age {
		return 0, age
	}
	return limit - age, age
}

func cacheSeconds(raw string) (time.Duration, bool) {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	n, err := strconv.ParseUint(raw, 10, 31)
	return time.Duration(n) * time.Second, err == nil
}
