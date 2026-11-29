package extract

import (
	"errors"
	"testing"
)

func TestIsFatalRenderError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "invalid revision is fatal",
			err:  errors.New("failed to get manifests: invalid revision: failed to determine semver constraint: improper constraint: foobar"),
			want: true,
		},
		{
			name: "known fatal error remains fatal",
			err:  errors.New("authentication required"),
			want: true,
		},
		{
			name: "unclassified error is not fatal",
			err:  errors.New("temporary network error"),
			want: false,
		},
		{
			name: "nil error is not fatal",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isFatalRenderError(tt.err); got != tt.want {
				t.Errorf("isFatalRenderError(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}
