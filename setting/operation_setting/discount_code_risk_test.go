package operation_setting

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscountCodeRiskPolicy(t *testing.T) {
	p, err := ParseDiscountCodeRiskPolicy("")
	require.NoError(t, err)
	assert.False(t, p.Enabled)
	for _, raw := range []string{`null`, `[]`, `{"enabled":"true"}`, `{"retention_days":0}`, `{"retention_days":366}`, `{"user_attempts_per_minute":-1}`, `{"ip_attempts_per_minute":10001}`, `{"blocked_user_ids":[0]}`, `{"blocked_ips":["bad-ip"]}`} {
		_, err := ParseDiscountCodeRiskPolicy(raw)
		require.Error(t, err, raw)
	}
	p, err = ParseDiscountCodeRiskPolicy(`{"enabled":true,"blocked_ips":["::ffff:192.0.2.1"]}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"192.0.2.1"}, p.BlockedIPs)
}
