package utils

import "math"

// roundToDecimals rounds a float to the specified number of decimal places.
// Uses floor rounding for sizes to avoid exceeding available balance.
func RoundToDecimals(value float64, decimals int) float64 {
	multiplier := math.Pow(10, float64(decimals))
	return math.Floor(value*multiplier) / multiplier
}

// RoundPrice rounds price to 2 decimal places (Polymarket requirement for maker amount)
func RoundPrice(price float64) float64 {
	return RoundToDecimals(price, 2)
}

// RoundSize rounds size to the nearest integer (Polymarket requirement for taker amount)
func RoundSize(size float64) float64 {
	n := RoundToDecimals(size, 0)
	if n < 5 {
		n = 5
	}
	return n
}

func RoundSizeForSell(size float64) float64 {
	n := RoundToDecimals(size, 2)
	return n
}
