package bridgesync

import (
	"testing"

	"github.com/agglayer/aggkit/aggkit/config/types"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/stretchr/testify/require"
)

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name          string
		config        Config
		expectedError string
	}{
		{
			name: "valid config",
			config: Config{
				BlockFinality: aggkittypes.SafeBlock,
			},
			expectedError: "",
		},
		{
			name: "valid config with SyncFromInBridges true",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.TrueMode,
			},
			expectedError: "",
		},
		{
			name: "valid config with SyncFromInBridges false",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.FalseMode,
			},
			expectedError: "",
		},
		{
			name: "valid config with SyncFromInBridges auto",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.AutoMode,
			},
			expectedError: "",
		},
		{
			name: "valid config with empty SyncFromInBridges",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.TrueFalseAutoMode{},
			},
			expectedError: "",
		},
		{
			name: "valid config with legacy Downloader",
			config: Config{
				BlockFinality: aggkittypes.SafeBlock,
				Downloader:    types.LegacyDownloader,
			},
			expectedError: "",
		},
		{
			name: "valid config with multidownloader Downloader",
			config: Config{
				BlockFinality: aggkittypes.SafeBlock,
				Downloader:    types.Multidownloader,
			},
			expectedError: "",
		},
		{
			name: "valid config with zero value Downloader",
			config: Config{
				BlockFinality: aggkittypes.SafeBlock,
				Downloader:    types.Downloader(""),
			},
			expectedError: "",
		},
		{
			name: "invalid config with invalid Downloader",
			config: Config{
				BlockFinality: aggkittypes.SafeBlock,
				Downloader:    types.Downloader("invalid_value"),
			},
			expectedError: "invalid Downloader value:",
		},
		{
			name: "invalid config with invalid BlockFinality",
			config: Config{
				BlockFinality: aggkittypes.BlockNumberFinality{
					Block:  aggkittypes.Latest,
					Offset: 1, // Invalid: LatestBlock cannot have positive offset
				},
			},
			expectedError: "invalid BlockFinality configuration:",
		},
		{
			name: "invalid config with invalid SyncFromInBridges",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.TrueFalseAutoMode{Mode: "invalid_value"},
			},
			expectedError: "invalid SyncFromInBridges value:",
		},
		{
			name: "invalid config with numeric SyncFromInBridges",
			config: Config{
				BlockFinality:     aggkittypes.SafeBlock,
				SyncFromInBridges: types.TrueFalseAutoMode{Mode: "123"},
			},
			expectedError: "invalid SyncFromInBridges value:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()

			if tt.expectedError == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Contains(t, err.Error(), tt.expectedError)
			}
		})
	}
}
