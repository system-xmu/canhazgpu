package cli

import (
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardEnforcementFromConfigAndFlags(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	viper.SetConfigType("yaml")
	require.NoError(t, viper.ReadConfig(strings.NewReader(`guard:
  enforce: true
  enforce-users: [alice, bob]
  max-warnings: 0
  kill-signal: SIGKILL
`)))
	bindAllFlags()
	settings, err := guardSettingsFromConfig()
	require.NoError(t, err)
	assert.True(t, settings.Enforce)
	assert.Equal(t, []string{"alice", "bob"}, settings.EnforceUsers)
	assert.Zero(t, settings.MaxWarnings)
	assert.Equal(t, "SIGKILL", settings.KillSignal)

	flag := guardCmd.Flags().Lookup("enforce-users")
	previousUsers, err := guardCmd.Flags().GetStringSlice("enforce-users")
	require.NoError(t, err)
	previousChanged := flag.Changed
	t.Cleanup(func() {
		_ = flag.Value.(pflag.SliceValue).Replace(previousUsers)
		flag.Changed = previousChanged
	})
	require.NoError(t, guardCmd.Flags().Set("enforce-users", "carol,dave"))
	settings, err = guardSettingsFromConfig()
	require.NoError(t, err)
	assert.Equal(t, []string{"carol", "dave"}, settings.EnforceUsers)

	viper.Set("guard.kill-signal", "SIGUSR1")
	_, err = guardSettingsFromConfig()
	require.ErrorContains(t, err, "invalid kill-signal")
}
