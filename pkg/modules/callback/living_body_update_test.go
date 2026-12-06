package modcb

import "testing"

func TestLivingBodyUpdateClassRequiresOneExactFixedTrailer(t *testing.T) {
	for _, tc := range []struct {
		name             string
		positive, reason []string
		want             string
	}{
		{"exact", nil, []string{BodyUpdateLivingState}, BodyUpdateLivingState},
		{"mixed", []string{"1"}, []string{BodyUpdateLivingState}, BodyUpdateMissing},
		{"duplicate", nil, []string{BodyUpdateLivingState, BodyUpdateLivingState}, BodyUpdateMissing},
		{"alias", nil, []string{BodyUpdateLivingState + " "}, BodyUpdateMissing},
		{"detail", nil, []string{BodyUpdateLivingState + " 0x0096"}, BodyUpdateMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BodyUpdateResult(tc.positive, tc.reason); got != tc.want {
				t.Fatal(got, tc.want)
			}
		})
	}
}
