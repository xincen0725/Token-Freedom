package usagestats

import "testing"

// pyRound reproduces Python round(value, digits): ties go to the even decimal
// digit on the exact binary value (0.125 -> 0.12, 0.375 -> 0.38), and values
// whose binary form sits just under the tie (2.675 -> 2.67) round down.
func TestPyRoundMatchesPythonTiesToEven(t *testing.T) {
	cases := []struct {
		value  float64
		digits int
		want   float64
	}{
		{0.125, 2, 0.12},
		{0.375, 2, 0.38},
		{2.675, 2, 2.67},
		{1.005, 2, 1.0},
		{2.5, 0, 2},
		{3.5, 0, 4},
		{2.345, 2, 2.35},
		{0.0, 2, 0},
		{1066.6666666666667, 1, 1066.7},
	}
	for _, tc := range cases {
		if got := pyRound(tc.value, tc.digits); got != tc.want {
			t.Errorf("pyRound(%v, %d) = %v, want %v", tc.value, tc.digits, got, tc.want)
		}
	}
}

func TestNumberParsesJSONScalarsLikePythonFloat(t *testing.T) {
	cases := []struct {
		input any
		want  float64
	}{
		{nil, 0}, {12.5, 12.5}, {int(3), 3}, {true, 1}, {false, 0},
		{"0.5", 0.5}, {" 7 ", 7}, {"", 0}, {"abc", 0}, {map[string]any{}, 0},
	}
	for _, tc := range cases {
		if got := number(tc.input); got != tc.want {
			t.Errorf("number(%#v) = %v, want %v", tc.input, got, tc.want)
		}
	}
}
