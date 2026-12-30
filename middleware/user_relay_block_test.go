package middleware

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFormatRelayBlockRemaining(t *testing.T) {
	tests := []struct {
		name    string
		seconds int64
		want    string
	}{
		{name: "under a minute", seconds: 30, want: "less than 1 minute"},
		{name: "minutes", seconds: 5 * 60, want: "5 minutes"},
		{name: "hours and minutes", seconds: 2*60*60 + 5*60, want: "2 hours 5 minutes"},
		{name: "days", seconds: 2 * 24 * 60 * 60, want: "2 days"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, formatRelayBlockRemaining(test.seconds))
		})
	}
}
