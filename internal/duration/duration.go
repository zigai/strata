package duration

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"time"
)

const (
	day  = 24 * time.Hour
	week = 7 * day

	decimalBase  = 10
	maxFracScale = uint64(1_000_000_000_000_000_000)
	maxDuration  = uint64(math.MaxInt64)
)

var (
	ErrEmpty = errors.New("empty duration string")

	errInvalidDuration = errors.New("invalid duration")
)

// Parse is [time.ParseDuration] extended with day (d) and week (w) units.
func Parse(s string) (time.Duration, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0, ErrEmpty
	}

	if !strings.ContainsAny(trimmed, "wdWD") {
		d, err := time.ParseDuration(trimmed)
		if err != nil {
			return 0, fmt.Errorf("parse duration %q: %w", s, err)
		}

		return d, nil
	}

	d, ok := parseExtended(trimmed)
	if !ok {
		return 0, fmt.Errorf("parse duration %q: %w", s, errInvalidDuration)
	}

	return d, nil
}

func parseExtended(s string) (time.Duration, bool) {
	neg := false
	if s[0] == '-' || s[0] == '+' {
		neg = s[0] == '-'
		s = s[1:]
	}

	if s == "" {
		return 0, false
	}

	var total uint64

	limit := maxDuration
	if neg {
		limit++
	}

	for s != "" {
		part, next, ok := scanComponent(s)
		if !ok || part > limit-total {
			return 0, false
		}

		total += part
		s = next
	}

	return applySign(total, neg), true
}

func scanComponent(s string) (uint64, string, bool) {
	intPart, fracPart, fracScale, rest, ok := scanNumber(s)
	if !ok || rest == "" {
		return 0, "", false
	}

	unit, next, ok := scanUnit(rest)
	if !ok {
		return 0, "", false
	}

	part, ok := scaleDuration(intPart, fracPart, fracScale, unit)
	if !ok {
		return 0, "", false
	}

	return part, next, true
}

func applySign(total uint64, neg bool) time.Duration {
	if !neg {
		return time.Duration(total) //nolint:gosec // parseExtended bounds total <= math.MaxInt64
	}

	if total == maxDuration+1 {
		return math.MinInt64
	}

	return -time.Duration(total) //nolint:gosec // parseExtended bounds total <= math.MaxInt64 here
}

func scanNumber(s string) (uint64, uint64, uint64, string, bool) {
	intPart, i, hasInt, ok := scanDigits(s)
	if !ok {
		return 0, 0, 0, "", false
	}

	var (
		fracPart uint64
		scale    = uint64(1)
		hasFrac  bool
	)

	if i < len(s) && s[i] == '.' {
		fracPart, scale, i, hasFrac = scanFraction(s, i+1)
	}

	if !hasInt && !hasFrac {
		return 0, 0, 0, "", false
	}

	return intPart, fracPart, scale, s[i:], true
}

func scanDigits(s string) (uint64, int, bool, bool) {
	var (
		value  uint64
		hasInt bool
		i      int
	)

	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		digit := uint64(s[i] - '0')
		if value > (math.MaxUint64-digit)/decimalBase {
			return 0, 0, false, false
		}

		value = value*decimalBase + digit
		hasInt = true
		i++
	}

	return value, i, hasInt, true
}

func scanFraction(s string, start int) (uint64, uint64, int, bool) {
	var (
		fracPart uint64
		scale    = uint64(1)
		hasFrac  bool
		i        = start
	)

	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		hasFrac = true

		if scale < maxFracScale {
			fracPart = fracPart*decimalBase + uint64(s[i]-'0')
			scale *= decimalBase
		}

		i++
	}

	return fracPart, scale, i, hasFrac
}

func scanUnit(s string) (uint64, string, bool) {
	end := 0
	for end < len(s) && (s[end] < '0' || s[end] > '9') && s[end] != '.' {
		end++
	}

	unit, ok := unitDuration(s[:end])
	if !ok {
		return 0, "", false
	}

	return unit, s[end:], true
}

func unitDuration(unit string) (uint64, bool) {
	switch unit {
	case "ns":
		return uint64(time.Nanosecond), true
	case "us", "µs", "μs":
		return uint64(time.Microsecond), true
	case "ms":
		return uint64(time.Millisecond), true
	case "s":
		return uint64(time.Second), true
	case "m":
		return uint64(time.Minute), true
	case "h":
		return uint64(time.Hour), true
	case "d", "D":
		return uint64(day), true
	case "w", "W":
		return uint64(week), true
	default:
		return 0, false
	}
}

func scaleDuration(intPart uint64, fracPart uint64, fracScale uint64, unit uint64) (uint64, bool) {
	hi, lo := bits.Mul64(intPart, unit)
	if hi != 0 {
		return 0, false
	}

	if fracPart == 0 {
		return lo, true
	}

	fhi, flo := bits.Mul64(fracPart, unit)
	fracNs, _ := bits.Div64(fhi, flo, fracScale)

	sum, carry := bits.Add64(lo, fracNs, 0)
	if carry != 0 {
		return 0, false
	}

	return sum, true
}
