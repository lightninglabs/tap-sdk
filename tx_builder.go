package tapsdk

import (
	"bytes"
	"context"
	"fmt"
	"sync"

	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/lightninglabs/tap-sdk/internal/anchor"
)

// AnchorFunder funds the anchor transaction when the caller pays for it
// instead of the backend. It receives the anchor PSBT template and the fee
// rate of SetFeeRate, and returns the funded PSBT, which Commit passes to
// CommitVirtualPsbtsWithRequest with SkipFunding set.
//
// The funder appends its inputs, each with its WitnessUtxo, and any outputs of
// its own, such as change. It keeps every input of the template, and every
// output of the template unchanged at its index. A Taproot output it adds
// carries its TaprootInternalKey, because Commit builds an exclusion proof for
// it. It leaves its inputs unsigned, because Commit changes the transaction:
// the AnchorSigner signs them afterwards. Commit checks that the funder kept
// the template and that the inputs cover the outputs. A transaction without a
// fee is accepted, for a caller that pays with a child transaction.
//
// The funder runs again when Commit is retried. It runs while the builder is
// locked, so it must not call the builder.
type AnchorFunder func(ctx context.Context, anchorTemplate []byte,
	feeRate FeeRate) ([]byte, error)

// AnchorSigner signs and finalizes the caller's inputs of the anchor PSBT the
// backend returns after Commit. It returns the PSBT that PublishAndLogTransfer
// extracts and broadcasts, or finalizes with SignAnchorInputs. The proofs of
// the transfer commit to the transaction, so the signer must not change it, and
// the builder rejects a result whose unsigned transaction differs. A fee
// belongs in the AnchorFunder. The signer runs while the builder is locked, so
// it must not call the builder.
type AnchorSigner func(ctx context.Context, anchorPsbt []byte) ([]byte, error)

type txBuilderOptions struct {
	skipBroadcast bool
}

// TxBuilderOption configures TxBuilder finish/execute behavior.
type TxBuilderOption func(*txBuilderOptions)

// WithSkipBroadcast leaves the finalized anchor transaction unbroadcast.
func WithSkipBroadcast() TxBuilderOption {
	return func(o *txBuilderOptions) {
		o.skipBroadcast = true
	}
}

func applyTxBuilderOptions(opts []TxBuilderOption) *txBuilderOptions {
	o := &txBuilderOptions{}
	for _, opt := range opts {
		opt(o)
	}

	return o
}

// TxBuilder builds address-based Taproot Asset transfers.
//
// Address-based transfers use Taproot Asset addresses, which include
// proof courier information for automatic proof delivery.
//
// For interactive transfers where the receiver provides keys directly,
// use InteractiveTxBuilder instead.
type TxBuilder struct {
	walletKit WalletKitClient

	recipients []Recipient
	inputs     []PrevID
	feeRate    FeeRate

	fundedPsbts  [][]byte
	passivePsbts [][]byte
	signedPsbts  [][]byte
	anchorPsbt   []byte

	changeOutputIndex int32
	lockedUTXOs       []Outpoint

	// signPassive is set when the passive PSBTs come from the builder's
	// own Fund, which leaves them unsigned.
	signPassive bool

	// anchorSigned is set once the AnchorSigner signed the committed
	// anchor PSBT, so a retried Finish publishes it without signing it
	// again.
	anchorSigned bool

	anchorFunder     AnchorFunder
	anchorSigner     AnchorSigner
	signAnchorInputs bool
	label            string
	finished         bool
	mu               sync.Mutex
}

// newTxBuilder creates a new TxBuilder instance.
func newTxBuilder(wallet WalletKitClient) *TxBuilder {
	feeRate, _ := NewFeeRateSatPerVByte(1)

	return &TxBuilder{
		walletKit:         wallet,
		feeRate:           feeRate,
		changeOutputIndex: -1,
	}
}

// AddRecipient adds a recipient with an explicit send amount.
func (b *TxBuilder) AddRecipient(address string, amount uint64) *TxBuilder {
	b.recipients = append(
		b.recipients, RecipientWithAmount(address, amount),
	)
	return b
}

// AddTapAddress adds a recipient that uses the amount embedded in the address.
func (b *TxBuilder) AddTapAddress(address string) *TxBuilder {
	b.recipients = append(
		b.recipients, RecipientWithEmbeddedAmount(address),
	)
	return b
}

// SetRecipients sets the recipients for the transaction.
func (b *TxBuilder) SetRecipients(recipients []Recipient) *TxBuilder {
	b.recipients = recipients
	return b
}

// AddInput adds a specific input to the transaction.
func (b *TxBuilder) AddInput(input PrevID) *TxBuilder {
	b.inputs = append(b.inputs, input)
	return b
}

// SetFeeRate sets the fee rate. Default is 1 sat/vB.
func (b *TxBuilder) SetFeeRate(feeRate FeeRate) *TxBuilder {
	b.feeRate = feeRate
	return b
}

// SetFundedPsbts injects externally funded virtual PSBTs into the builder,
// one per asset issuance the transfer spends.
func (b *TxBuilder) SetFundedPsbts(fundedPsbts ...[]byte) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.fundedPsbts = clone2Dimensional(fundedPsbts)
	return b
}

// SetSignedPsbts injects externally signed virtual PSBTs into the builder,
// one per asset issuance the transfer spends.
func (b *TxBuilder) SetSignedPsbts(signedPsbts ...[]byte) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.signedPsbts = clone2Dimensional(signedPsbts)
	return b
}

// SetAnchorPsbt injects an externally finalized anchor PSBT into the builder.
func (b *TxBuilder) SetAnchorPsbt(anchorPsbt []byte) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.anchorPsbt = append([]byte(nil), anchorPsbt...)
	b.anchorSigned = false
	return b
}

// SetPassivePsbts injects externally produced passive asset PSBTs. The
// builder does not sign them, so they must come signed.
func (b *TxBuilder) SetPassivePsbts(passivePsbts [][]byte) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.passivePsbts = clone2Dimensional(passivePsbts)
	b.signPassive = false
	return b
}

// SetAnchorFunder sets the callback that funds the BTC anchor PSBT template
// before Commit, skipping backend anchor funding. It needs a backend that
// implements CustomAnchorWalletKitClient.
func (b *TxBuilder) SetAnchorFunder(funder AnchorFunder) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.anchorFunder = funder
	return b
}

// SetAnchorSigner sets the callback used to finalize the BTC anchor PSBT
// between Commit and Finish.
func (b *TxBuilder) SetAnchorSigner(signer AnchorSigner) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.anchorSigner = signer
	b.anchorSigned = false
	return b
}

// SetSignAnchorInputs asks the backend to sign and finalize the asset anchor
// inputs it owns during PublishAndLogTransfer. It needs a backend that
// implements CustomAnchorWalletKitClient.
func (b *TxBuilder) SetSignAnchorInputs(sign bool) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.signAnchorInputs = sign
	return b
}

// SetLabel sets the transfer label recorded by PublishAndLogTransfer. It needs
// a backend that implements CustomAnchorWalletKitClient.
func (b *TxBuilder) SetLabel(label string) *TxBuilder {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.label = label
	return b
}

// Fund funds the transaction and returns the funded transfer details.
func (b *TxBuilder) Fund(ctx context.Context) (*FundedTransfer,
	error) {

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.finished {
		return nil, ErrBuilderFinished
	}

	if len(b.recipients) == 0 {
		return nil, ErrNoRecipients
	}
	if err := b.checkClient(); err != nil {
		return nil, wrapErr("Fund", err)
	}

	recipients, err := normaliseSendRecipients(b.recipients, true)
	if err != nil {
		return nil, wrapErr("Fund", err)
	}

	resp, err := b.walletKit.FundTransfer(ctx, recipients, b.inputs)
	if err != nil {
		return nil, wrapErr("Fund", err)
	}

	b.fundedPsbts = clone2Dimensional(resp.FundedPsbts)
	b.passivePsbts = clone2Dimensional(resp.PassiveAssetPsbts)
	b.signPassive = true

	return resp, nil
}

// Sign signs the funded virtual transactions, and the passive ones the
// builder's Fund produced, and returns the signed active PSBTs in the order of
// the funded ones.
func (b *TxBuilder) Sign(ctx context.Context) ([][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.finished {
		return nil, ErrBuilderFinished
	}
	if len(b.fundedPsbts) == 0 {
		return nil, ErrNotFunded
	}
	if err := b.checkClient(); err != nil {
		return nil, wrapErr("Sign", err)
	}

	if err := b.sign(ctx); err != nil {
		return nil, wrapErr("Sign", err)
	}

	return clone2Dimensional(b.signedPsbts), nil
}

// sign signs every funded virtual transaction, and the passive ones the
// builder's Fund produced. The caller holds the lock.
func (b *TxBuilder) sign(ctx context.Context) error {
	signedPsbts, err := b.signPackets(ctx, b.fundedPsbts)
	if err != nil {
		return err
	}

	// A passive packet set with SetPassivePsbts comes signed.
	if b.signPassive && len(b.passivePsbts) > 0 {
		signedPassive, err := b.signPackets(ctx, b.passivePsbts)
		if err != nil {
			return fmt.Errorf("sign passive packet: %w", err)
		}
		b.passivePsbts = signedPassive
		b.signPassive = false
	}
	b.signedPsbts = signedPsbts

	return nil
}

// signPackets signs virtual transactions with the backend, in order.
func (b *TxBuilder) signPackets(ctx context.Context,
	packets [][]byte) ([][]byte, error) {

	signed := make([][]byte, len(packets))
	for idx, packet := range packets {
		signedPsbt, err := b.walletKit.SignVirtualPsbt(ctx, packet)
		if err != nil {
			return nil, err
		}

		signed[idx] = append([]byte(nil), signedPsbt...)
	}

	return signed, nil
}

// Commit commits the signed transaction and returns the committed transfer.
func (b *TxBuilder) Commit(ctx context.Context) (
	*CommittedTransfer, error) {

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.finished {
		return nil, ErrBuilderFinished
	}
	if len(b.signedPsbts) == 0 {
		return nil, ErrNotSigned
	}
	if err := b.checkClient(); err != nil {
		return nil, wrapErr("Commit", err)
	}

	resp, err := b.commitVirtualPsbts(ctx)
	if err != nil {
		return nil, wrapErr("Commit", err)
	}

	b.applyCommitResponse(resp)

	return committedTransferFromResponse(resp), nil
}

// Finish publishes the transaction and returns the finalized packet.
//
// A publish can fail after the backend recorded the transfer: the embedded
// engine then returns codes.Unavailable and broadcasts the transaction again
// until it confirms. Retry with Finish, which publishes the same signed
// transaction without calling the AnchorSigner again. A new builder funds a new
// transfer, which pays again.
func (b *TxBuilder) Finish(ctx context.Context, opts ...TxBuilderOption) (
	*AssetPacket, error) {

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.finished {
		return nil, ErrBuilderFinished
	}
	if len(b.anchorPsbt) == 0 {
		return nil, ErrNotCommitted
	}
	if err := b.checkClient(); err != nil {
		return nil, wrapErr("Finish", err)
	}

	if err := b.signAnchor(ctx); err != nil {
		return nil, wrapErr("Finish", err)
	}

	o := applyTxBuilderOptions(opts)
	resp, err := b.publishAndLog(ctx, o.skipBroadcast)
	if err != nil {
		return nil, wrapErr("Finish", err)
	}

	b.finished = true

	return resp, nil
}

// Execute funds, signs, commits, and publishes the transaction. A publish that
// fails after the backend recorded the transfer is retried with Finish, as
// Finish describes.
func (b *TxBuilder) Execute(ctx context.Context, opts ...TxBuilderOption) (
	*AssetPacket, error) {

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.finished {
		return nil, ErrBuilderFinished
	}
	if err := b.checkClient(); err != nil {
		return nil, wrapErr("Execute", err)
	}

	// Fund if not already funded.
	if len(b.fundedPsbts) == 0 {
		if len(b.recipients) == 0 {
			return nil, ErrNoRecipients
		}

		recipients, err := normaliseSendRecipients(b.recipients, true)
		if err != nil {
			return nil, wrapErr("Fund", err)
		}

		resp, err := b.walletKit.FundTransfer(
			ctx, recipients, b.inputs,
		)
		if err != nil {
			return nil, wrapErr("Fund", err)
		}

		b.fundedPsbts = clone2Dimensional(resp.FundedPsbts)
		b.passivePsbts = clone2Dimensional(resp.PassiveAssetPsbts)
		b.signPassive = true
	}

	// Sign.
	if err := b.sign(ctx); err != nil {
		return nil, wrapErr("Sign", err)
	}

	// Commit.
	commitResp, err := b.commitVirtualPsbts(ctx)
	if err != nil {
		return nil, wrapErr("Commit", err)
	}

	b.applyCommitResponse(commitResp)

	if err := b.signAnchor(ctx); err != nil {
		return nil, wrapErr("Finish", err)
	}

	// Finish.
	o := applyTxBuilderOptions(opts)
	resp, err := b.publishAndLog(ctx, o.skipBroadcast)
	if err != nil {
		return nil, wrapErr("Finish", err)
	}

	b.finished = true

	return resp, nil
}

func (b *TxBuilder) publishAndLog(ctx context.Context,
	skipBroadcast bool) (*AssetPacket, error) {

	if advanced, ok := b.walletKit.(CustomAnchorWalletKitClient); ok {
		return advanced.PublishAndLogTransferWithRequest(
			ctx, &PublishAndLogTransferRequest{
				AnchorPsbt:            b.anchorPsbt,
				VirtualPsbts:          b.signedPsbts,
				PassiveAssetPsbts:     b.passivePsbts,
				ChangeOutputIndex:     b.changeOutputIndex,
				LockedUTXOs:           b.lockedUTXOs,
				SkipAnchorTxBroadcast: skipBroadcast,
				Label:                 b.label,
				SignAnchorInputs:      b.signAnchorInputs,
			},
		)
	}
	return b.walletKit.PublishAndLogTransfer(
		ctx, b.anchorPsbt, b.signedPsbts, b.passivePsbts,
		skipBroadcast,
	)
}

func (b *TxBuilder) commitVirtualPsbts(ctx context.Context) (
	*CommitVirtualPsbtsResponse, error) {

	virtualPsbts := b.signedPsbts
	advanced, ok := b.walletKit.(CustomAnchorWalletKitClient)
	if !ok {
		legacy, err := b.walletKit.CommitVirtualPsbts(
			ctx, virtualPsbts, b.passivePsbts, b.feeRate,
		)
		if err != nil {
			return nil, err
		}

		return &CommitVirtualPsbtsResponse{
			AnchorPsbt:        legacy.AnchorPsbt,
			VirtualPsbts:      legacy.VirtualPsbts,
			PassiveAssetPsbts: legacy.PassiveAssetPsbts,
			ChangeOutputIndex: -1,
		}, nil
	}

	anchorPsbt, err := anchor.PreparePsbt(virtualPsbts, b.passivePsbts)
	if err != nil {
		return nil, err
	}

	funding := AnchorFundingPlan{
		ChangeOutput: AnchorChangeOutput{
			Mode: AnchorChangeOutputAdd,
		},
		Fee: AnchorFee{
			Mode:    AnchorFeeSatPerVByte,
			FeeRate: b.feeRate,
		},
	}
	if b.anchorFunder != nil {
		funded, err := b.anchorFunder(ctx, anchorPsbt, b.feeRate)
		if err != nil {
			return nil, err
		}
		if err := checkFundedAnchor(anchorPsbt, funded); err != nil {
			return nil, err
		}
		anchorPsbt = funded
		funding = AnchorFundingPlan{SkipFunding: true}
	}

	return advanced.CommitVirtualPsbtsWithRequest(
		ctx, &CommitVirtualPsbtsRequest{
			AnchorPsbt:        anchorPsbt,
			VirtualPsbts:      virtualPsbts,
			PassiveAssetPsbts: b.passivePsbts,
			Funding:           funding,
		},
	)
}

func (b *TxBuilder) applyCommitResponse(resp *CommitVirtualPsbtsResponse) {
	b.anchorPsbt = append([]byte(nil), resp.AnchorPsbt...)
	b.anchorSigned = false
	b.changeOutputIndex = resp.ChangeOutputIndex
	b.lockedUTXOs = append([]Outpoint(nil), resp.LockedUTXOs...)

	if len(resp.VirtualPsbts) > 0 {
		b.signedPsbts = clone2Dimensional(resp.VirtualPsbts)
	}
	if len(resp.PassiveAssetPsbts) > 0 {
		b.passivePsbts = clone2Dimensional(resp.PassiveAssetPsbts)
	}
}

func committedTransferFromResponse(
	resp *CommitVirtualPsbtsResponse) *CommittedTransfer {

	return &CommittedTransfer{
		AnchorPsbt:        resp.AnchorPsbt,
		VirtualPsbts:      resp.VirtualPsbts,
		PassiveAssetPsbts: resp.PassiveAssetPsbts,
	}
}

func (b *TxBuilder) signAnchor(ctx context.Context) error {
	if b.anchorSigner == nil || b.anchorSigned {
		return nil
	}

	signedAnchorPsbt, err := b.anchorSigner(ctx, b.anchorPsbt)
	if err != nil {
		return err
	}
	err = checkSignedAnchor(b.anchorPsbt, signedAnchorPsbt)
	if err != nil {
		return err
	}

	b.anchorPsbt = append([]byte(nil), signedAnchorPsbt...)
	b.anchorSigned = true
	return nil
}

// checkClient fails before the first backend call when the backend cannot
// serve an option the builder was given.
func (b *TxBuilder) checkClient() error {
	if _, ok := b.walletKit.(CustomAnchorWalletKitClient); ok {
		return nil
	}

	switch {
	case b.anchorFunder != nil:
		return fmt.Errorf("anchor funder requires a " +
			"CustomAnchorWalletKitClient")

	case b.signAnchorInputs:
		return fmt.Errorf("signing anchor inputs requires a " +
			"CustomAnchorWalletKitClient")

	case b.label != "":
		return fmt.Errorf("a transfer label requires a " +
			"CustomAnchorWalletKitClient")
	}

	return nil
}

// checkFundedAnchor checks that a funder kept the inputs of the anchor
// template and its outputs at their indexes, on which the proofs of Commit
// depend, and that the inputs of the funded transaction cover its outputs.
func checkFundedAnchor(rawTemplate, rawFunded []byte) error {
	if len(rawFunded) == 0 {
		return fmt.Errorf("anchor funder returned empty anchor PSBT")
	}
	template, err := psbt.NewFromRawBytes(
		bytes.NewReader(rawTemplate), false,
	)
	if err != nil {
		return fmt.Errorf("decode anchor template: %w", err)
	}
	funded, err := psbt.NewFromRawBytes(bytes.NewReader(rawFunded), false)
	if err != nil {
		return fmt.Errorf("decode funded anchor PSBT: %w", err)
	}

	fundedInputs := make(map[wire.OutPoint]struct{})
	for _, txIn := range funded.UnsignedTx.TxIn {
		_, ok := fundedInputs[txIn.PreviousOutPoint]
		if ok {
			return fmt.Errorf("funded anchor transaction "+
				"spends %v twice", txIn.PreviousOutPoint)
		}
		fundedInputs[txIn.PreviousOutPoint] = struct{}{}
	}
	for _, txIn := range template.UnsignedTx.TxIn {
		_, ok := fundedInputs[txIn.PreviousOutPoint]
		if !ok {
			return fmt.Errorf("anchor funder dropped template "+
				"input %v", txIn.PreviousOutPoint)
		}
	}

	templateOutputs := template.UnsignedTx.TxOut
	if len(funded.UnsignedTx.TxOut) < len(templateOutputs) {
		return fmt.Errorf("anchor funder dropped template outputs")
	}
	for idx, want := range templateOutputs {
		got := funded.UnsignedTx.TxOut[idx]
		keptKey := bytes.Equal(
			funded.Outputs[idx].TaprootInternalKey,
			template.Outputs[idx].TaprootInternalKey,
		)
		if got.Value != want.Value ||
			!bytes.Equal(got.PkScript, want.PkScript) || !keptKey {

			return fmt.Errorf("anchor funder changed template "+
				"output %d", idx)
		}
	}

	fee, err := funded.GetTxFee()
	if err != nil {
		return fmt.Errorf("funded anchor PSBT: %w", err)
	}
	if fee < 0 {
		return fmt.Errorf("funded anchor transaction outputs exceed "+
			"its inputs by %v", -fee)
	}

	return nil
}

// checkSignedAnchor checks that a signer left the committed anchor
// transaction as it was, since the proofs of the transfer commit to it.
func checkSignedAnchor(committed, signed []byte) error {
	committedPkt, err := psbt.NewFromRawBytes(
		bytes.NewReader(committed), false,
	)
	if err != nil {
		return fmt.Errorf("decode committed anchor PSBT: %w", err)
	}
	signedPkt, err := psbt.NewFromRawBytes(bytes.NewReader(signed), false)
	if err != nil {
		return fmt.Errorf("decode signed anchor PSBT: %w", err)
	}

	if signedPkt.UnsignedTx.TxHash() != committedPkt.UnsignedTx.TxHash() {
		return fmt.Errorf("anchor signer changed the anchor " +
			"transaction")
	}

	return nil
}

// clone2Dimensional performs a deep copy of a slice of byte slices.
func clone2Dimensional(src [][]byte) [][]byte {
	if src == nil {
		return nil
	}

	clone := make([][]byte, len(src))
	for i := range src {
		clone[i] = append([]byte(nil), src[i]...)
	}

	return clone
}
