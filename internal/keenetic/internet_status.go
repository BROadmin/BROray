package keenetic

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// InternetOutage reports a recent, reliable Keenetic Internet Checker result
// for all controls when the IPv6 route table shows no independent exit.
func (n *NDMC) InternetOutage(ctx context.Context) bool {
	reply, err := n.run(ctx, "-c", "show internet status")
	if err != nil || ctx.Err() != nil {
		return false
	}
	checked, negative := negativeInternetCheck(string(reply))
	if !negative || !noAlternateIPv6WAN() {
		return false
	}
	// The checker uses Keenetic's civil clock. BROray's process may use UTC.
	clock, err := n.run(ctx, "-c", "show clock date")
	if err != nil || ctx.Err() != nil {
		return false
	}
	now, ok := parseKeeneticClock(string(clock))
	return ok && recentInternetCheck(checked, now)
}

// ConfirmedLocalTime returns Keenetic's civil clock after time synchronisation
// is confirmed. Its location is only a placeholder for civil fields.
func (n *NDMC) ConfirmedLocalTime(ctx context.Context) (time.Time, error) {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil || state == unix.TIME_ERROR || tx.Status&unix.STA_UNSYNC != 0 {
		// Keenetic's NTP client can adjust time while leaving STA_UNSYNC set.
		status, err := n.run(ctx, "-c", "show ntp status")
		if err != nil || !confirmedKeeneticNTP(string(status)) {
			return time.Time{}, errors.New("router clock is not synchronised")
		}
	}
	clock, err := n.run(ctx, "-c", "show clock date")
	if err != nil {
		return time.Time{}, err
	}
	if civil, ok := parseKeeneticClock(string(clock)); ok {
		return civil, ctx.Err()
	}
	return time.Time{}, errors.New("invalid router civil clock")
}

func confirmedKeeneticNTP(reply string) bool {
	if len(reply) > 4096 {
		return false
	}
	fields := make(map[string]string, 5)
	for line := range strings.SplitSeq(reply, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch key {
		case "elapsed", "accurate", "synchronized", "ndsstime", "usertime":
			if _, duplicate := fields[key]; duplicate {
				return false
			}
			fields[key] = strings.TrimSpace(value)
		}
	}
	_, err := strconv.ParseUint(fields["elapsed"], 10, 64)
	return err == nil && fields["accurate"] == "yes" && fields["synchronized"] == "yes" &&
		fields["ndsstime"] == "no" && fields["usertime"] == "no"
}

func negativeInternetCheck(reply string) (string, bool) {
	if len(reply) > 32<<10 {
		return "", false
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(reply, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch key {
		case "checked", "reliable", "gateway-accessible", "dns-accessible", "host-accessible", "internet":
			if _, duplicate := fields[key]; duplicate {
				return "", false
			}
			fields[key] = strings.TrimSpace(value)
		}
	}
	if fields["reliable"] != "yes" || fields["gateway-accessible"] != "no" || fields["dns-accessible"] != "no" ||
		fields["internet"] != "no" {
		return "", false
	}
	// Some firmware revisions omit this optional Internet Checker field.
	if host, reported := fields["host-accessible"]; reported && host != "no" {
		return "", false
	}
	checked := fields["checked"]
	return checked, checked != ""
}

func recentInternetCheck(stamp string, now time.Time) bool {
	checked, err := time.Parse(time.ANSIC, stamp)
	age := now.Sub(checked)
	return err == nil && age >= 0 && age <= 90*time.Second
}

func parseKeeneticClock(reply string) (time.Time, bool) {
	if len(reply) > 4096 {
		return time.Time{}, false
	}
	parts := make(map[string]int, 6)
	for line := range strings.SplitSeq(reply, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch key {
		case "year", "month", "day", "hour", "min", "sec":
			number, err := strconv.Atoi(strings.TrimSpace(value))
			if _, duplicate := parts[key]; err != nil || duplicate {
				return time.Time{}, false
			}
			parts[key] = number
		}
	}
	if len(parts) != 6 || parts["year"] < 1970 || parts["year"] > 9999 {
		return time.Time{}, false
	}
	// Use a common location solely to subtract the two native civil times.
	now := time.Date(parts["year"], time.Month(parts["month"]), parts["day"],
		parts["hour"], parts["min"], parts["sec"], 0, time.UTC)
	year, month, day := now.Date()
	hour, minute, second := now.Clock()
	valid := year == parts["year"] && int(month) == parts["month"] && day == parts["day"] &&
		hour == parts["hour"] && minute == parts["min"] && second == parts["sec"]
	return now, valid
}
