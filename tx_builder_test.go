package tapsdk

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/lightninglabs/taproot-assets/address"
	"github.com/lightninglabs/taproot-assets/asset"
	"github.com/lightninglabs/taproot-assets/tappsbt"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// MockWalletKitClient is a mock for WalletKitClient.
type MockWalletKitClient struct {
	mock.Mock
}

// legacyOnlyWalletKitClient deliberately exposes only the original interface
// even when its delegate also implements the optional advanced extension.
type legacyOnlyWalletKitClient struct {
	WalletKitClient
}

func (m *MockWalletKitClient) FundTransfer(ctx context.Context,
	recipients []Recipient, inputs []PrevID) (
	*FundedTransfer, error) {

	args := m.Called(ctx, recipients, inputs)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*FundedTransfer), args.Error(1)
}

func (m *MockWalletKitClient) SignVirtualPsbt(ctx context.Context,
	fundedPsbt []byte) ([]byte, error) {

	args := m.Called(ctx, fundedPsbt)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).([]byte), args.Error(1)
}

func (m *MockWalletKitClient) CommitVirtualPsbts(ctx context.Context,
	virtualPsbts [][]byte, passivePsbts [][]byte,
	feeRate FeeRate) (*CommittedTransfer, error) {

	args := m.Called(ctx, virtualPsbts, passivePsbts, feeRate)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*CommittedTransfer), args.Error(1)
}

func (m *MockWalletKitClient) CommitVirtualPsbtsWithRequest(
	ctx context.Context,
	req *CommitVirtualPsbtsRequest) (*CommitVirtualPsbtsResponse, error) {

	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*CommitVirtualPsbtsResponse), args.Error(1)
}

func (m *MockWalletKitClient) PublishAndLogTransfer(ctx context.Context,
	anchorPsbt []byte, virtualPsbts [][]byte, passivePsbts [][]byte,
	skipAnchorTxBroadcast bool) (*AssetPacket, error) {

	args := m.Called(
		ctx, anchorPsbt, virtualPsbts, passivePsbts,
		skipAnchorTxBroadcast,
	)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*AssetPacket), args.Error(1)
}

func (m *MockWalletKitClient) PublishAndLogTransferWithRequest(
	ctx context.Context,
	req *PublishAndLogTransferRequest) (*AssetPacket, error) {

	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*AssetPacket), args.Error(1)
}

func (m *MockWalletKitClient) DeriveScriptKey(ctx context.Context) (
	*ScriptKey, error) {

	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*ScriptKey), args.Error(1)
}

func (m *MockWalletKitClient) DeriveInternalKey(ctx context.Context) (
	*InternalKey, error) {

	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*InternalKey), args.Error(1)
}

func (m *MockWalletKitClient) FundInteractivePsbt(ctx context.Context,
	psbt []byte) (*FundedTransfer, error) {

	args := m.Called(ctx, psbt)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*FundedTransfer), args.Error(1)
}

func (m *MockWalletKitClient) AnchorVirtualPsbts(ctx context.Context,
	signedPsbts [][]byte) (*AssetTransfer, error) {

	args := m.Called(ctx, signedPsbts)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*AssetTransfer), args.Error(1)
}

func (m *MockWalletKitClient) QueryInternalKey(
	ctx context.Context,
	internalKey []byte) (*KeyDescriptor, error) {

	args := m.Called(ctx, internalKey)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*KeyDescriptor), args.Error(1)
}

func (m *MockWalletKitClient) QueryScriptKey(
	ctx context.Context,
	tweakedScriptKey []byte) (*ScriptKey, error) {

	args := m.Called(ctx, tweakedScriptKey)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*ScriptKey), args.Error(1)
}

func (m *MockWalletKitClient) ProveAssetOwnership(
	ctx context.Context,
	req *ProveOwnershipRequest) (
	*OwnershipProof, error) {

	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*OwnershipProof),
		args.Error(1)
}

func (m *MockWalletKitClient) VerifyAssetOwnership(
	ctx context.Context,
	req *VerifyOwnershipRequest) (
	*VerifyOwnershipResponse, error) {

	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*VerifyOwnershipResponse),
		args.Error(1)
}

func (m *MockWalletKitClient) RemoveUTXOLease(
	ctx context.Context,
	outpoint Outpoint) error {

	args := m.Called(ctx, outpoint)

	return args.Error(0)
}

func (m *MockWalletKitClient) DeclareScriptKey(
	ctx context.Context,
	req *DeclareScriptKeyRequest) (
	*ScriptKey, error) {

	args := m.Called(ctx, req)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).(*ScriptKey), args.Error(1)
}

func (m *MockWalletKitClient) ExportBackup(ctx context.Context,
	mode BackupMode) ([]byte, error) {

	args := m.Called(ctx, mode)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	return args.Get(0).([]byte), args.Error(1)
}

func (m *MockWalletKitClient) ImportBackup(ctx context.Context,
	backup []byte) (uint32, error) {

	args := m.Called(ctx, backup)
	return uint32(args.Int(0)), args.Error(1)
}

func testVirtualPsbt(t *testing.T, seed byte) []byte {
	t.Helper()

	keyBytes := make([]byte, 32)
	keyBytes[31] = seed
	_, pubKey := btcec.PrivKeyFromBytes(keyBytes)

	var assetID asset.ID
	assetID[31] = seed

	packet := &tappsbt.VPacket{
		Inputs: []*tappsbt.VInput{
			{
				PrevID: asset.PrevID{
					OutPoint: wire.OutPoint{
						Index: uint32(seed),
					},
					ID:        assetID,
					ScriptKey: asset.ToSerialized(pubKey),
				},
				Anchor: tappsbt.Anchor{
					Value:       1_000,
					PkScript:    []byte{0x51},
					InternalKey: pubKey,
				},
			},
		},
		Outputs: []*tappsbt.VOutput{
			{
				Amount:                  1,
				ScriptKey:               asset.NewScriptKey(pubKey),
				AnchorOutputIndex:       0,
				AnchorOutputInternalKey: pubKey,
			},
		},
		ChainParams: &address.RegressionNetTap,
	}

	encoded, err := tappsbt.Encode(packet)
	require.NoError(t, err)

	return encoded
}

func commitVirtualPsbtsReq(virtualPsbts [][]byte, passivePsbts [][]byte,
	feeRate FeeRate) any {

	return mock.MatchedBy(func(req *CommitVirtualPsbtsRequest) bool {
		return req != nil &&
			len(req.AnchorPsbt) > 0 &&
			reflect.DeepEqual(req.VirtualPsbts, virtualPsbts) &&
			reflect.DeepEqual(req.PassiveAssetPsbts, passivePsbts) &&
			req.Funding.ChangeOutput.Mode == AnchorChangeOutputAdd &&
			req.Funding.Fee.Mode == AnchorFeeSatPerVByte &&
			req.Funding.Fee.FeeRate == feeRate
	})
}

func publishAndLogTransferReq(anchorPsbt []byte, virtualPsbts [][]byte,
	passivePsbts [][]byte, changeOutputIndex int32,
	lockedUTXOs []Outpoint, skipBroadcast bool) any {

	return mock.MatchedBy(func(req *PublishAndLogTransferRequest) bool {
		return reflect.DeepEqual(req.AnchorPsbt, anchorPsbt) &&
			reflect.DeepEqual(req.VirtualPsbts, virtualPsbts) &&
			reflect.DeepEqual(req.PassiveAssetPsbts, passivePsbts) &&
			req.ChangeOutputIndex == changeOutputIndex &&
			reflect.DeepEqual(req.LockedUTXOs, lockedUTXOs) &&
			req.SkipAnchorTxBroadcast == skipBroadcast
	})
}

func TestTxBuilder_Execute(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	// Test data
	ctx := context.Background()
	addr := encodeV2NoAmount(t)
	amount := uint64(100)
	feeRate := mustFeeRateSatPerVByte(t, 50)
	fundedPsbt := []byte("funded_psbt")
	signedPsbt := testVirtualPsbt(t, 1)
	anchorPsbt := []byte("anchor_psbt")
	finalAnchorTx := []byte("final_anchor_tx")
	lockedUTXOs := []Outpoint{{Index: 7}}

	// 1. Fund
	mockWalletKit.On("FundTransfer", ctx, mock.MatchedBy(
		func(recipients []Recipient) bool {
			return len(recipients) == 1 &&
				recipients[0].Address == addr &&
				recipientAmountIs(recipients[0], amount)
		}), mock.Anything).Return(&FundedTransfer{
		FundedPsbts: [][]byte{fundedPsbt},
	}, nil)

	// 2. Sign
	mockWalletKit.On("SignVirtualPsbt", ctx, fundedPsbt).Return(
		signedPsbt, nil)

	// 3. Commit
	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq([][]byte{signedPsbt}, nil, feeRate)).
		Return(
			&CommitVirtualPsbtsResponse{
				AnchorPsbt:        anchorPsbt,
				VirtualPsbts:      [][]byte{signedPsbt},
				ChangeOutputIndex: 2,
				LockedUTXOs:       lockedUTXOs,
			}, nil)

	// 4. Finish
	expectedPacket := &AssetPacket{
		AnchorTransaction:   finalAnchorTx,
		VirtualTransactions: [][]byte{signedPsbt},
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, [][]byte{signedPsbt},
			nil, 2, lockedUTXOs, false)).Return(expectedPacket,
		nil)

	// Execute all steps manually.
	builder := newTxBuilder(mockWalletKit)
	builder.AddRecipient(addr, amount).SetFeeRate(feeRate)

	funded, err := builder.Fund(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]byte{fundedPsbt}, funded.FundedPsbts)

	signed, err := builder.Sign(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]byte{signedPsbt}, signed)

	committed, err := builder.Commit(ctx)
	require.NoError(t, err)
	require.Equal(t, anchorPsbt, committed.AnchorPsbt)
	require.Equal(t, [][]byte{signedPsbt}, committed.VirtualPsbts)

	packet, err := builder.Finish(ctx)
	require.NoError(t, err)

	require.Equal(t, finalAnchorTx, packet.AnchorTransaction)
	require.Equal(t, [][]byte{signedPsbt}, packet.VirtualTransactions)

	// Verify re-calling Finish fails
	_, err = builder.Finish(ctx)
	require.ErrorIs(t, err, ErrBuilderFinished)

	mockWalletKit.AssertExpectations(t)
}

// TestTxBuilderSignsEveryPacket funds a transfer into one virtual PSBT per
// asset issuance it spends, and signs, commits and publishes all of them in
// one anchor transaction.
func TestTxBuilderSignsEveryPacket(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	addr := encodeV2NoAmount(t)
	feeRate := mustFeeRateSatPerVByte(t, 1)
	funded := [][]byte{[]byte("funded_a"), []byte("funded_b")}
	signed := [][]byte{testVirtualPsbt(t, 1), testVirtualPsbt(t, 2)}
	anchorPsbt := []byte("anchor_psbt")

	mockWalletKit.On("FundTransfer", ctx, mock.Anything, mock.Anything).
		Return(&FundedTransfer{FundedPsbts: funded}, nil)
	for idx := range funded {
		mockWalletKit.On("SignVirtualPsbt", ctx, funded[idx]).Return(
			signed[idx], nil,
		)
	}
	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq(signed, nil, feeRate)).Return(
		&CommitVirtualPsbtsResponse{
			AnchorPsbt:        anchorPsbt,
			VirtualPsbts:      signed,
			ChangeOutputIndex: -1,
		}, nil)
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, signed, nil, -1, nil,
			false)).Return(&AssetPacket{
		VirtualTransactions: signed,
	}, nil)

	packet, err := newTxBuilder(mockWalletKit).
		AddRecipient(addr, 120).
		SetFeeRate(feeRate).
		Execute(ctx)
	require.NoError(t, err)
	require.Equal(t, signed, packet.VirtualTransactions)

	mockWalletKit.AssertExpectations(t)
}

func TestTxBuilder_StateInjection(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	fundedPsbt := []byte("funded_psbt")
	signedPsbt := testVirtualPsbt(t, 1)
	anchorPsbt := []byte("anchor_psbt")
	finalAnchorTx := []byte("final_anchor_tx")
	passivePsbts := [][]byte{testVirtualPsbt(t, 2)}
	defaultFeeRate := mustFeeRateSatPerVByte(t, 1)
	lockedUTXOs := []Outpoint{{Index: 9}}

	// Inject externally produced PSBTs to skip earlier steps.
	builder := newTxBuilder(mockWalletKit)
	builder.SetFundedPsbts(fundedPsbt).
		SetSignedPsbts(signedPsbt).
		SetPassivePsbts(passivePsbts)

	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq(
			[][]byte{signedPsbt}, passivePsbts, defaultFeeRate,
		)).Return(
		&CommitVirtualPsbtsResponse{
			AnchorPsbt:        anchorPsbt,
			VirtualPsbts:      [][]byte{signedPsbt},
			PassiveAssetPsbts: passivePsbts,
			ChangeOutputIndex: 3,
			LockedUTXOs:       lockedUTXOs,
		}, nil)

	expectedPacket := &AssetPacket{
		AnchorTransaction:   finalAnchorTx,
		VirtualTransactions: [][]byte{signedPsbt},
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, [][]byte{signedPsbt},
			passivePsbts, 3, lockedUTXOs, false)).Return(
		expectedPacket, nil)

	_, err := builder.Commit(ctx)
	require.NoError(t, err)

	packet, err := builder.Finish(ctx)
	require.NoError(t, err)
	require.Equal(t, expectedPacket, packet)

	mockWalletKit.AssertExpectations(t)
}

func TestTxBuilder_ExecuteWithSkipBroadcast(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	addr := encodeV2NoAmount(t)
	amount := uint64(100)
	fundedPsbt := []byte("funded_psbt")
	signedPsbt := testVirtualPsbt(t, 1)
	anchorPsbt := []byte("anchor_psbt")
	finalAnchorTx := []byte("final_anchor_tx")

	mockWalletKit.On("FundTransfer", ctx, mock.MatchedBy(
		func(recipients []Recipient) bool {
			return len(recipients) == 1 &&
				recipients[0].Address == addr &&
				recipientAmountIs(recipients[0], amount)
		}), mock.Anything).Return(&FundedTransfer{
		FundedPsbts: [][]byte{fundedPsbt},
	}, nil)

	mockWalletKit.On("SignVirtualPsbt", ctx, fundedPsbt).Return(
		signedPsbt, nil)

	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq(
			[][]byte{signedPsbt}, nil,
			mustFeeRateSatPerVByte(t, 1),
		)).Return(
		&CommitVirtualPsbtsResponse{
			AnchorPsbt:        anchorPsbt,
			VirtualPsbts:      [][]byte{signedPsbt},
			ChangeOutputIndex: -1,
		}, nil)

	expectedPacket := &AssetPacket{
		AnchorTransaction:   finalAnchorTx,
		VirtualTransactions: [][]byte{signedPsbt},
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, [][]byte{signedPsbt},
			nil, -1, nil, true)).Return(expectedPacket, nil)

	builder := newTxBuilder(mockWalletKit).AddRecipient(addr, amount)
	packet, err := builder.Execute(ctx, WithSkipBroadcast())
	require.NoError(t, err)
	require.Equal(t, expectedPacket, packet)

	mockWalletKit.AssertExpectations(t)
}

// testAnchorScript is the Taproot script of the test anchor transactions.
var testAnchorScript = append(
	[]byte{txscript.OP_1, txscript.OP_DATA_32},
	bytes.Repeat([]byte{0xfa}, 32)...,
)

// testAnchor returns an anchor PSBT that spends one coin of 2,000 satoshis
// into one output of 1,000.
func testAnchor(t *testing.T) *psbt.Packet {
	t.Helper()

	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(
		&wire.OutPoint{Hash: chainhash.Hash{0xfa}}, nil, nil,
	))
	tx.AddTxOut(&wire.TxOut{Value: 1_000, PkScript: testAnchorScript})
	pkt, err := psbt.NewFromUnsignedTx(tx)
	require.NoError(t, err)
	pkt.Inputs[0].WitnessUtxo = &wire.TxOut{
		Value: 2_000, PkScript: testAnchorScript,
	}

	return pkt
}

// encodeTestPsbt serializes a PSBT.
func encodeTestPsbt(t *testing.T, pkt *psbt.Packet) []byte {
	t.Helper()

	var buf bytes.Buffer
	require.NoError(t, pkt.Serialize(&buf))

	return buf.Bytes()
}

// signTestAnchor gives the last input of an anchor PSBT a final witness,
// which leaves its transaction ID as it is.
func signTestAnchor(t *testing.T, raw []byte) []byte {
	t.Helper()

	pkt, err := psbt.NewFromRawBytes(bytes.NewReader(raw), false)
	require.NoError(t, err)
	pkt.Inputs[len(pkt.Inputs)-1].FinalScriptWitness = []byte{0x01, 0x00}

	return encodeTestPsbt(t, pkt)
}

func TestTxBuilder_AnchorSigning(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	signedPsbt := testVirtualPsbt(t, 1)
	anchorPsbt := encodeTestPsbt(t, testAnchor(t))
	signedAnchorPsbt := signTestAnchor(t, anchorPsbt)
	finalAnchorTx := []byte("final_anchor_tx")
	lockedUTXOs := []Outpoint{{Index: 11}}

	builder := newTxBuilder(mockWalletKit)
	builder.SetSignedPsbts(signedPsbt).SetAnchorSigner(
		func(_ context.Context, psbt []byte) ([]byte, error) {
			require.Equal(t, anchorPsbt, psbt)
			return signedAnchorPsbt, nil
		},
	)

	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq(
			[][]byte{signedPsbt}, nil,
			mustFeeRateSatPerVByte(t, 1),
		)).Return(
		&CommitVirtualPsbtsResponse{
			AnchorPsbt:        anchorPsbt,
			VirtualPsbts:      [][]byte{signedPsbt},
			ChangeOutputIndex: 4,
			LockedUTXOs:       lockedUTXOs,
		}, nil)

	expectedPacket := &AssetPacket{
		AnchorTransaction:   finalAnchorTx,
		VirtualTransactions: [][]byte{signedPsbt},
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(signedAnchorPsbt,
			[][]byte{signedPsbt}, nil, 4, lockedUTXOs,
			false)).Return(expectedPacket, nil)

	_, err := builder.Commit(ctx)
	require.NoError(t, err)

	packet, err := builder.Finish(ctx)
	require.NoError(t, err)
	require.Equal(t, expectedPacket, packet)

	mockWalletKit.AssertExpectations(t)
}

// TestTxBuilderRejectsChangedAnchor refuses to publish when the anchor signer
// returns another transaction than the committed one, since the proofs of the
// transfer commit to it.
func TestTxBuilderRejectsChangedAnchor(t *testing.T) {
	t.Parallel()

	anchorPsbt := encodeTestPsbt(t, testAnchor(t))
	changed := testAnchor(t)
	changed.UnsignedTx.AddTxOut(&wire.TxOut{
		Value: 500, PkScript: testAnchorScript,
	})
	changed.Outputs = append(changed.Outputs, psbt.POutput{})

	_, err := newTxBuilder(new(MockWalletKitClient)).
		SetSignedPsbts(testVirtualPsbt(t, 1)).
		SetAnchorPsbt(anchorPsbt).
		SetAnchorSigner(func(context.Context, []byte) ([]byte, error) {
			return encodeTestPsbt(t, changed), nil
		}).
		Finish(context.Background())
	require.ErrorContains(t, err, "anchor signer changed the anchor")
}

func TestTxBuilder_AnchorPsbtInjection(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	signedPsbt := []byte("signed_psbt")
	anchorPsbt := []byte("signed_anchor_psbt")
	finalAnchorTx := []byte("final_anchor_tx")

	builder := newTxBuilder(mockWalletKit)
	builder.SetSignedPsbts(signedPsbt).SetAnchorPsbt(anchorPsbt)

	expectedPacket := &AssetPacket{
		AnchorTransaction:   finalAnchorTx,
		VirtualTransactions: [][]byte{signedPsbt},
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, [][]byte{signedPsbt},
			nil, -1, nil, true)).Return(expectedPacket, nil)

	packet, err := builder.Finish(ctx, WithSkipBroadcast())
	require.NoError(t, err)
	require.Equal(t, expectedPacket, packet)

	mockWalletKit.AssertExpectations(t)
}

func TestTxBuilder_NoRecipients(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	builder := newTxBuilder(mockWalletKit)

	// Fund without setting recipients should fail.
	_, err := builder.Fund(ctx)
	require.ErrorIs(t, err, ErrNoRecipients)

	// Execute without setting recipients should fail.
	_, err = builder.Execute(ctx)
	require.ErrorIs(t, err, ErrNoRecipients)
}

func TestTxBuilder_AddTapAddressUsesEmbeddedAmount(t *testing.T) {
	mockWalletKit := new(MockWalletKitClient)

	ctx := context.Background()
	amount := uint64(42)
	addr := encodeEmbedded(t, amount, AddressVersionV1)
	fundedPsbt := []byte("funded_psbt")

	mockWalletKit.On("FundTransfer", ctx, mock.MatchedBy(
		func(recipients []Recipient) bool {
			return len(recipients) == 1 &&
				recipients[0].Address == addr &&
				recipientAmountIs(recipients[0], amount)
		}), mock.Anything).Return(&FundedTransfer{
		FundedPsbts: [][]byte{fundedPsbt},
	}, nil)

	builder := newTxBuilder(mockWalletKit).AddTapAddress(addr)

	funded, err := builder.Fund(ctx)
	require.NoError(t, err)
	require.Equal(t, [][]byte{fundedPsbt}, funded.FundedPsbts)

	mockWalletKit.AssertExpectations(t)
}

// TestCommittedTransferLegacyLiteral protects source compatibility for callers
// that used the original three-field unkeyed literal before the advanced
// custom-anchor response DTO was introduced.
func TestCommittedTransferLegacyLiteral(t *testing.T) {
	t.Parallel()

	legacy := CommittedTransfer{
		[]byte("anchor"), [][]byte{[]byte("active")},
		[][]byte{[]byte("passive")},
	}
	require.Equal(t, []byte("anchor"), legacy.AnchorPsbt)
}

func TestTxBuilderLegacyCommitDoesNotParsePackets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mockWalletKit := new(MockWalletKitClient)
	legacy := &legacyOnlyWalletKitClient{WalletKitClient: mockWalletKit}
	signed := []byte("legacy-client-owned-packet")
	feeRate, err := NewFeeRateSatPerVByte(1)
	require.NoError(t, err)
	mockWalletKit.On(
		"CommitVirtualPsbts", ctx, [][]byte{signed}, [][]byte(nil),
		feeRate,
	).Return(&CommittedTransfer{
		AnchorPsbt:   []byte("anchor"),
		VirtualPsbts: [][]byte{signed},
	}, nil)

	builder := newTxBuilder(legacy)
	builder.signedPsbts = [][]byte{signed}
	builder.feeRate = feeRate
	response, err := builder.commitVirtualPsbts(ctx)
	require.NoError(t, err)
	require.Equal(t, int32(-1), response.ChangeOutputIndex)
	mockWalletKit.AssertExpectations(t)
}

// testFundAnchor funds an anchor template with a coin of 10,000 satoshis and
// change that leaves fee satoshis to the miner.
func testFundAnchor(t *testing.T, template []byte, fee int64) *psbt.Packet {
	t.Helper()

	pkt, err := psbt.NewFromRawBytes(bytes.NewReader(template), false)
	require.NoError(t, err)

	coin := wire.OutPoint{Hash: chainhash.Hash{0xfb}, Index: 1}
	pkt.UnsignedTx.AddTxIn(wire.NewTxIn(&coin, nil, nil))
	pkt.Inputs = append(pkt.Inputs, psbt.PInput{
		WitnessUtxo: &wire.TxOut{
			Value: 10_000, PkScript: testAnchorScript,
		},
	})

	change := -fee
	for _, input := range pkt.Inputs {
		change += input.WitnessUtxo.Value
	}
	for _, txOut := range pkt.UnsignedTx.TxOut {
		change -= txOut.Value
	}
	pkt.UnsignedTx.AddTxOut(&wire.TxOut{
		Value: change, PkScript: testAnchorScript,
	})
	pkt.Outputs = append(pkt.Outputs, psbt.POutput{})

	return pkt
}

// TestTxBuilderCallerFundedAnchor exercises the caller-funded address-send
// flow: every active and passive virtual PSBT is signed, the anchor funder
// funds the template built from them at the builder's fee rate, Commit runs
// with SkipFunding, the anchor signer signs the caller's inputs, and
// PublishAndLogTransfer receives SignAnchorInputs and Label.
func TestTxBuilderCallerFundedAnchor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mockWalletKit := new(MockWalletKitClient)
	addr := encodeV2NoAmount(t)
	feeRate := mustFeeRateSatPerVByte(t, 7)

	fundedActive := [][]byte{[]byte("funded_a"), []byte("funded_b")}
	fundedPassive := [][]byte{[]byte("funded_passive")}
	signedActive := [][]byte{testVirtualPsbt(t, 1), testVirtualPsbt(t, 2)}
	signedPassive := [][]byte{testVirtualPsbt(t, 3)}
	finalAnchorTx := []byte("final_anchor_tx")

	mockWalletKit.On("FundTransfer", ctx, mock.Anything, mock.Anything).
		Return(&FundedTransfer{
			FundedPsbts:       fundedActive,
			PassiveAssetPsbts: fundedPassive,
		}, nil)
	for idx := range fundedActive {
		mockWalletKit.On("SignVirtualPsbt", ctx, fundedActive[idx]).
			Return(signedActive[idx], nil)
	}
	mockWalletKit.On("SignVirtualPsbt", ctx, fundedPassive[0]).
		Return(signedPassive[0], nil)

	// The backend commits to the funded transaction as it is, and the
	// funder fills the response in once it ran.
	var (
		fundedAnchor, signedAnchor []byte
		committed                  = &CommitVirtualPsbtsResponse{
			VirtualPsbts:      signedActive,
			PassiveAssetPsbts: signedPassive,
			ChangeOutputIndex: -1,
		}
	)
	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		mock.MatchedBy(func(req *CommitVirtualPsbtsRequest) bool {
			return req != nil &&
				bytes.Equal(req.AnchorPsbt, fundedAnchor) &&
				reflect.DeepEqual(
					req.VirtualPsbts, signedActive,
				) &&
				reflect.DeepEqual(
					req.PassiveAssetPsbts, signedPassive,
				) &&
				req.Funding.SkipFunding
		})).Return(committed, nil)

	expectedPacket := &AssetPacket{
		AnchorTransaction:        finalAnchorTx,
		VirtualTransactions:      signedActive,
		PassiveAssetTransactions: signedPassive,
	}
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		mock.MatchedBy(func(req *PublishAndLogTransferRequest) bool {
			return req != nil &&
				bytes.Equal(req.AnchorPsbt, signedAnchor) &&
				reflect.DeepEqual(
					req.VirtualPsbts, signedActive,
				) &&
				reflect.DeepEqual(
					req.PassiveAssetPsbts, signedPassive,
				) &&
				req.ChangeOutputIndex == -1 &&
				req.SignAnchorInputs &&
				req.Label == "caller-funded" &&
				!req.SkipAnchorTxBroadcast
		})).Return(expectedPacket, nil)

	var (
		gotTemplate []byte
		gotFeeRate  FeeRate
	)
	packet, err := newTxBuilder(mockWalletKit).
		AddRecipient(addr, 120).
		SetFeeRate(feeRate).
		SetAnchorFunder(func(_ context.Context, template []byte,
			rate FeeRate) ([]byte, error) {

			gotTemplate = append([]byte(nil), template...)
			gotFeeRate = rate
			fundedAnchor = encodeTestPsbt(
				t, testFundAnchor(t, template, 700),
			)
			committed.AnchorPsbt = fundedAnchor

			return fundedAnchor, nil
		}).
		SetAnchorSigner(func(_ context.Context,
			anchorPsbt []byte) ([]byte, error) {

			require.Equal(t, fundedAnchor, anchorPsbt)
			signedAnchor = signTestAnchor(t, anchorPsbt)

			return signedAnchor, nil
		}).
		SetSignAnchorInputs(true).
		SetLabel("caller-funded").
		Execute(ctx)
	require.NoError(t, err)
	require.Equal(t, expectedPacket, packet)
	require.Equal(t, feeRate, gotFeeRate)

	// The template spends the inputs of the signed active and passive
	// packets.
	template, err := psbt.NewFromRawBytes(
		bytes.NewReader(gotTemplate), false,
	)
	require.NoError(t, err)
	var spent []uint32
	for _, txIn := range template.UnsignedTx.TxIn {
		spent = append(spent, txIn.PreviousOutPoint.Index)
	}
	require.ElementsMatch(t, []uint32{1, 2, 3}, spent)

	mockWalletKit.AssertExpectations(t)
}

// TestTxBuilderSignsOnlyOwnPassive signs the passive packets of the builder's
// own Fund and leaves those set with SetPassivePsbts as they come.
func TestTxBuilderSignsOnlyOwnPassive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mockWalletKit := new(MockWalletKitClient)
	funded := []byte("funded")
	signed := testVirtualPsbt(t, 1)
	passive := [][]byte{testVirtualPsbt(t, 2)}
	anchorPsbt := encodeTestPsbt(t, testAnchor(t))

	mockWalletKit.On("SignVirtualPsbt", ctx, funded).Return(signed, nil)
	mockWalletKit.On("CommitVirtualPsbtsWithRequest", ctx,
		commitVirtualPsbtsReq(
			[][]byte{signed}, passive, mustFeeRateSatPerVByte(t, 1),
		)).Return(&CommitVirtualPsbtsResponse{
		AnchorPsbt:        anchorPsbt,
		VirtualPsbts:      [][]byte{signed},
		PassiveAssetPsbts: passive,
		ChangeOutputIndex: -1,
	}, nil)
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx,
		publishAndLogTransferReq(anchorPsbt, [][]byte{signed}, passive,
			-1, nil, false)).Return(&AssetPacket{}, nil)

	_, err := newTxBuilder(mockWalletKit).
		SetFundedPsbts(funded).
		SetPassivePsbts(passive).
		Execute(ctx)
	require.NoError(t, err)
	mockWalletKit.AssertNumberOfCalls(t, "SignVirtualPsbt", 1)
	mockWalletKit.AssertExpectations(t)
}

// TestTxBuilderCallerFundedErrors refuses a funding that drops or changes
// the template, or whose outputs exceed its inputs, before Commit reaches the
// backend, and an option the backend cannot serve before the first backend
// call.
func TestTxBuilderCallerFundedErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	fundingTests := []struct {
		name    string
		fund    func(t *testing.T, template []byte) []byte
		wantErr string
	}{{
		name: "empty funded anchor psbt",
		fund: func(*testing.T, []byte) []byte {
			return nil
		},
		wantErr: "empty anchor PSBT",
	}, {
		name: "dropped template input",
		fund: func(t *testing.T, template []byte) []byte {
			pkt := testFundAnchor(t, template, 700)
			pkt.UnsignedTx.TxIn = pkt.UnsignedTx.TxIn[1:]
			pkt.Inputs = pkt.Inputs[1:]

			return encodeTestPsbt(t, pkt)
		},
		wantErr: "dropped template input",
	}, {
		name: "changed template output",
		fund: func(t *testing.T, template []byte) []byte {
			pkt := testFundAnchor(t, template, 700)
			pkt.UnsignedTx.TxOut[0].Value += 5_000
			pkt.UnsignedTx.TxOut[1].Value -= 5_000

			return encodeTestPsbt(t, pkt)
		},
		wantErr: "changed template output 0",
	}, {
		name: "input spent twice",
		fund: func(t *testing.T, template []byte) []byte {
			pkt := testFundAnchor(t, template, 700)
			pkt.UnsignedTx.AddTxIn(wire.NewTxIn(
				&pkt.UnsignedTx.TxIn[0].PreviousOutPoint,
				nil, nil,
			))
			pkt.Inputs = append(pkt.Inputs, pkt.Inputs[0])

			return encodeTestPsbt(t, pkt)
		},
		wantErr: "twice",
	}, {
		name: "outputs exceed inputs",
		fund: func(t *testing.T, template []byte) []byte {
			return encodeTestPsbt(
				t, testFundAnchor(t, template, -1),
			)
		},
		wantErr: "outputs exceed its inputs",
	}}
	for _, tc := range fundingTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The backend has no expectation, so Commit must not
			// reach it.
			builder := newTxBuilder(new(MockWalletKitClient)).
				SetSignedPsbts(testVirtualPsbt(t, 1)).
				SetAnchorFunder(func(_ context.Context,
					template []byte, _ FeeRate) ([]byte,
					error) {

					return tc.fund(t, template), nil
				})

			_, err := builder.Commit(ctx)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("anchor funder requires custom anchor client",
		func(t *testing.T) {
			t.Parallel()

			legacy := &legacyOnlyWalletKitClient{
				WalletKitClient: new(MockWalletKitClient),
			}
			builder := newTxBuilder(legacy).
				SetSignedPsbts([]byte("signed")).
				SetAnchorFunder(func(context.Context, []byte,
					FeeRate) ([]byte, error) {

					return []byte("funded"), nil
				})

			_, err := builder.Commit(ctx)
			require.ErrorContains(
				t, err, "CustomAnchorWalletKitClient",
			)
		})

	t.Run("sign anchor inputs requires custom anchor client",
		func(t *testing.T) {
			t.Parallel()

			legacy := &legacyOnlyWalletKitClient{
				WalletKitClient: new(MockWalletKitClient),
			}
			builder := newTxBuilder(legacy).
				SetSignedPsbts([]byte("signed")).
				SetAnchorPsbt([]byte("anchor")).
				SetSignAnchorInputs(true)

			_, err := builder.Finish(ctx)
			require.ErrorContains(
				t, err, "CustomAnchorWalletKitClient",
			)
		})

	// The legacy backend has no expectation, so signing must not reach it.
	t.Run("sign checks the client", func(t *testing.T) {
		t.Parallel()

		legacy := &legacyOnlyWalletKitClient{
			WalletKitClient: new(MockWalletKitClient),
		}
		_, err := newTxBuilder(legacy).
			SetFundedPsbts([]byte("funded")).
			SetLabel("legacy").
			Sign(ctx)
		require.ErrorContains(t, err, "CustomAnchorWalletKitClient")
	})

	// The legacy backend has no expectation, so funding must not reach it.
	t.Run("label requires custom anchor client", func(t *testing.T) {
		t.Parallel()

		legacy := &legacyOnlyWalletKitClient{
			WalletKitClient: new(MockWalletKitClient),
		}
		_, err := newTxBuilder(legacy).
			AddRecipient(encodeV2NoAmount(t), 10).
			SetLabel("legacy").
			Execute(ctx)
		require.ErrorContains(t, err, "CustomAnchorWalletKitClient")
	})
}

// TestTxBuilderFinishRetry publishes the signed anchor transaction again when
// a Finish is retried after a failed publish, without calling the anchor
// signer a second time, since a finalized PSBT cannot be finalized again.
func TestTxBuilderFinishRetry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mockWalletKit := new(MockWalletKitClient)
	signedPsbt := testVirtualPsbt(t, 1)
	anchorPsbt := encodeTestPsbt(t, testAnchor(t))
	signedAnchor := signTestAnchor(t, anchorPsbt)
	published := publishAndLogTransferReq(
		signedAnchor, [][]byte{signedPsbt}, nil, -1, nil, false,
	)
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx, published).
		Return(nil, errors.New("broadcast failed")).Once()
	mockWalletKit.On("PublishAndLogTransferWithRequest", ctx, published).
		Return(&AssetPacket{}, nil).Once()

	var signed int
	builder := newTxBuilder(mockWalletKit).
		SetSignedPsbts(signedPsbt).
		SetAnchorPsbt(anchorPsbt).
		SetAnchorSigner(func(_ context.Context,
			raw []byte) ([]byte, error) {

			signed++

			return signTestAnchor(t, raw), nil
		})

	_, err := builder.Finish(ctx)
	require.ErrorContains(t, err, "broadcast failed")
	_, err = builder.Finish(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, signed)

	mockWalletKit.AssertExpectations(t)
}

// TestTxBuilderSignsPassiveOnce signs the passive packets of the builder's
// own Fund once, however often the active ones are signed.
func TestTxBuilderSignsPassiveOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mockWalletKit := new(MockWalletKitClient)
	funded := []byte("funded")
	passive := []byte("passive")

	mockWalletKit.On("FundTransfer", ctx, mock.Anything, mock.Anything).
		Return(&FundedTransfer{
			FundedPsbts:       [][]byte{funded},
			PassiveAssetPsbts: [][]byte{passive},
		}, nil)
	mockWalletKit.On("SignVirtualPsbt", ctx, funded).
		Return(testVirtualPsbt(t, 1), nil)
	mockWalletKit.On("SignVirtualPsbt", ctx, passive).
		Return(testVirtualPsbt(t, 2), nil).Once()

	builder := newTxBuilder(mockWalletKit).
		AddRecipient(encodeV2NoAmount(t), 10)
	_, err := builder.Fund(ctx)
	require.NoError(t, err)
	_, err = builder.Sign(ctx)
	require.NoError(t, err)
	_, err = builder.Sign(ctx)
	require.NoError(t, err)

	mockWalletKit.AssertNumberOfCalls(t, "SignVirtualPsbt", 3)
	mockWalletKit.AssertExpectations(t)
}
