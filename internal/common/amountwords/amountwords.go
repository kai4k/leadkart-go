// Package amountwords writes an amount in paise as rupees in words, with
// Indian grouping (crore, lakh, thousand, hundred).
package amountwords

import (
	"errors"
	"strings"
)

// ErrNegative refuses an amount below zero: no printed document shows one.
var ErrNegative = errors.New("amountwords: negative amount")

const (
	paisePerRupee = 100
	crore         = 1_00_00_000
	lakh          = 1_00_000
	thousand      = 1_000
	hundred       = 100
)

var (
	units = [...]string{
		"", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine",
		"Ten", "Eleven", "Twelve", "Thirteen", "Fourteen", "Fifteen", "Sixteen", "Seventeen", "Eighteen", "Nineteen",
	}
	tens = [...]string{"", "", "Twenty", "Thirty", "Forty", "Fifty", "Sixty", "Seventy", "Eighty", "Ninety"}
)

// Rupees answers "Rupees <words> Only", or "Rupees <words> and <words> Paise
// Only" when paise remain. A hundred crore and more repeats the crore group.
func Rupees(paise int64) (string, error) {
	if paise < 0 {
		return "", ErrNegative
	}
	words := []string{"Rupees"}
	if rupees := paise / paisePerRupee; rupees == 0 {
		words = append(words, "Zero")
	} else {
		words = appendNumber(words, rupees)
	}
	if rest := paise % paisePerRupee; rest > 0 {
		words = appendNumber(append(words, "and"), rest)
		words = append(words, "Paise")
	}
	return strings.Join(append(words, "Only"), " "), nil
}

// appendNumber appends the words of n > 0.
func appendNumber(words []string, n int64) []string {
	if n >= crore {
		words = append(appendNumber(words, n/crore), "Crore")
		n %= crore
	}
	for _, group := range []struct {
		size int64
		name string
	}{{lakh, "Lakh"}, {thousand, "Thousand"}, {hundred, "Hundred"}} {
		if n >= group.size {
			words = append(appendBelowHundred(words, n/group.size), group.name)
			n %= group.size
		}
	}
	return appendBelowHundred(words, n)
}

func appendBelowHundred(words []string, n int64) []string {
	if n >= int64(len(units)) {
		words = append(words, tens[n/10])
		n %= 10
	}
	if n > 0 {
		words = append(words, units[n])
	}
	return words
}
