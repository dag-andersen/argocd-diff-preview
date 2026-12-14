package diff

import "testing"

func TestStatsInfo_ContainerRestarts(t *testing.T) {
	const base = "[Applications: 0], [Full Run: 0s], [Rendering: 0s], [Cluster: 0s], [Argo CD: 0s]"
	tests := []struct {
		name   string
		stats  StatsInfo
		suffix string
	}{
		{name: "no restarts"},
		{name: "with restarts", stats: StatsInfo{ContainerRestartDetected: true}, suffix: ", [Container restart 🚨]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, want := tt.stats.Stats(), base+tt.suffix; got != want {
				t.Errorf("Stats() = %q, want %q", got, want)
			}
		})
	}
}
