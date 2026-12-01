package rest

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnmarshalAssetAnchorOutpoint(t *testing.T) {
	hash := strings.Repeat("0123456789abcdef", 4)
	for _, test := range []struct {
		name   string
		anchor *jsonChainAnchor
		valid  bool
	}{
		{"missing", nil, true},
		{"unconfirmed", &jsonChainAnchor{}, true},
		{"canonical", &jsonChainAnchor{
			AnchorOutpoint: hash + ":7"}, true},
		{"uppercase", &jsonChainAnchor{
			AnchorOutpoint: strings.ToUpper(hash) + ":7"}, false},
		{"short hash", &jsonChainAnchor{
			AnchorOutpoint: "1:7"}, false},
		{"zero padded index", &jsonChainAnchor{
			AnchorOutpoint: hash + ":07"}, false},
		{"signed index", &jsonChainAnchor{
			AnchorOutpoint: hash + ":+7"}, false},
		{"overflow index", &jsonChainAnchor{
			AnchorOutpoint: hash + ":4294967296"}, false},
		{"malformed", &jsonChainAnchor{AnchorOutpoint: hash}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Round-trip the public JSON name as well as the typed
			// mapper.
			raw, err := json.Marshal(map[string]any{
				"asset_genesis": &jsonGenesisInfo{
					GenesisPoint: hash + ":1",
					AssetID: hex.EncodeToString(
						restTestAssetID,
					),
					AssetType: "NORMAL",
				},
				"script_key": hex.EncodeToString(
					restTestPubKey,
				),
				"chain_anchor": test.anchor,
			})
			require.NoError(t, err)
			var asset jsonAsset
			require.NoError(t, json.Unmarshal(raw, &asset))
			record, err := unmarshalAsset(&asset)
			if !test.valid {
				require.ErrorContains(
					t,
					err,
					"canonical anchor outpoint",
				)
				require.Nil(t, record)
				return
			}
			require.NoError(t, err)
			if test.anchor == nil ||
				test.anchor.AnchorOutpoint == "" {

				require.Nil(t, record.AnchorOutpoint)
				return
			}
			require.NotNil(t, record.AnchorOutpoint)
			require.Equal(
				t,
				hash+":7",
				record.AnchorOutpoint.String(),
			)
			require.EqualValues(t, 7, record.AnchorOutpoint.Index)
			require.EqualValues(
				t,
				0xef,
				record.AnchorOutpoint.Txid[0],
			)
			require.EqualValues(
				t,
				0x01,
				record.AnchorOutpoint.Txid[31],
			)
		})
	}
}

func TestUnmarshalAssetDisplay(t *testing.T) {
	hash := strings.Repeat("0123456789abcdef", 4)
	for _, test := range []struct {
		name          string
		fields        map[string]any
		wantDisplay   uint32
		wantTimestamp int64
		wantErr       string
	}{
		{name: "missing"},
		{
			name: "set",
			fields: map[string]any{
				"chain_anchor": map[string]any{
					"block_timestamp": "1700000000",
				},
				"decimal_display": map[string]any{
					"decimal_display": 6,
				},
			},
			wantDisplay:   6,
			wantTimestamp: 1_700_000_000,
		},
		{
			name: "bad timestamp",
			fields: map[string]any{
				"chain_anchor": map[string]any{
					"block_timestamp": "soon",
				},
			},
			wantErr: "invalid block timestamp",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fields := map[string]any{
				"asset_genesis": &jsonGenesisInfo{
					GenesisPoint: hash + ":1",
					AssetID: hex.EncodeToString(
						restTestAssetID,
					),
					AssetType: "NORMAL",
				},
				"script_key": hex.EncodeToString(
					restTestPubKey,
				),
			}
			maps.Copy(fields, test.fields)
			raw, err := json.Marshal(fields)
			require.NoError(t, err)

			var asset jsonAsset
			require.NoError(t, json.Unmarshal(raw, &asset))
			record, err := unmarshalAsset(&asset)
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(
				t, test.wantDisplay, record.DecimalDisplay,
			)
			require.Equal(
				t, test.wantTimestamp,
				record.AnchorBlockTimestamp,
			)
		})
	}
}
