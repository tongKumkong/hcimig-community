package trace

import (
	"math"
	"strconv"
)

// Num is a figure for a sentence of the record, with so many decimals. One below 1 has two
// digits instead: a copy that crawls gets 0.42 MB/s, and whoever is told 0 takes it for one
// that hangs.
func Num(f float64, decimals int) string {
	if f > 0 && f < 1 {
		return strconv.FormatFloat(Round(f, decimals), 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'f', decimals, 64)
}

// Round is the same for a field.
func Round(f float64, decimals int) float64 {
	switch {
	case math.IsNaN(f) || math.IsInf(f, 0):
		return 0 // JSON has neither
	case f > 0 && f < 1:
		f, _ = strconv.ParseFloat(strconv.FormatFloat(f, 'g', 2, 64), 64)
		return f
	}
	p := math.Pow10(decimals)
	return math.Round(f*p) / p
}
