package embedded

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	tapsdk "github.com/lightninglabs/tap-sdk"
	"github.com/lightninglabs/taproot-assets/fn"
	"github.com/lightninglabs/taproot-assets/tapsend"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// anchorInputWeight is the weight an asset anchor adds to a
	// transaction when it is spent through its key path with a default
	// sighash signature: a 41-byte input and a 66-byte witness.
	anchorInputWeight = 4*41 + 66

	// anchorDustFloor is the smallest value the engine leaves in an
	// output when it moves the value of the asset anchors off the outputs
	// that the host wallet funds.
	anchorDustFloor = 330
)

// errNoAnchorWallet is returned by SendAsset and EstimateSend of a client
// whose host set no AnchorWallet.
var errNoAnchorWallet = status.Error(codes.Unimplemented, "embedded: "+
	"sending needs a SendConfig with a Wallet")

// AnchorWallet is the host wallet that pays for the anchor transaction of a
// send. The engine holds no Bitcoin: the host wallet funds and signs the
// inputs that pay for the outputs and the fee, and the engine signs the inputs
// that spend its asset anchors.
type AnchorWallet interface {
	// EstimateFeeRate returns the fee rate at which a transaction
	// confirms within confTarget blocks.
	EstimateFeeRate(ctx context.Context,
		confTarget uint32) (tapsdk.FeeRate, error)

	// FundAnchor adds inputs of the host wallet, each with its
	// WitnessUtxo, and if needed an output for the change to a
	// transaction that has outputs only, so that it pays them and a fee
	// at feeRate. It returns the index of the change output, or -1
	// without one, and may reorder the outputs.
	//
	// The engine then puts its asset anchors ahead of these inputs and
	// pays for their weight from their value, which it took off the
	// outputs before. Every input must be native SegWit, because the
	// asset proofs commit to the ID of the transaction before it is
	// signed. A Taproot change output needs its TaprootInternalKey,
	// because the proofs show that it holds no asset.
	//
	// FundAnchor leases the inputs it adds unless it fails. A lease
	// should expire, because a run that stops before the transaction is
	// published never releases it.
	FundAnchor(ctx context.Context, packet *psbt.Packet,
		feeRate tapsdk.FeeRate) (int32, error)

	// SignAnchor signs and finalizes the inputs of the host wallet in the
	// anchor transaction, whose other inputs spend asset anchors.
	SignAnchor(ctx context.Context, packet *psbt.Packet) error

	// ReleaseAnchor releases the inputs FundAnchor added to a transaction
	// that is not published.
	ReleaseAnchor(ctx context.Context, packet *psbt.Packet) error
}

// SendEstimate is what a send costs the wallet in Bitcoin.
type SendEstimate struct {
	// FeeRate is the fee rate of the anchor transaction.
	FeeRate tapsdk.FeeRate

	// ChainFee is the fee of the anchor transaction in satoshis.
	ChainFee int64

	// RecipientAnchorValue is the satoshis that the anchor outputs of the
	// recipients hold. The sender pays them in addition to the fee.
	RecipientAnchorValue int64
}

// SendAsset pays Taproot Asset addresses in one call, as tapd does. The
// AnchorWallet of the SendConfig funds the anchor transaction and signs its own
// inputs, and the engine signs the asset inputs, records the transfer and
// broadcasts it. Sends run one at a time, because the engine leases no asset
// output. A send that fails before the engine records it releases the inputs
// of the host wallet. A send whose broadcast fails once the engine recorded it
// returns the recorded transfer, which the engine broadcasts again until it
// confirms, so a caller never pays twice for one send.
func (c *Client) SendAsset(ctx context.Context,
	req *tapsdk.SendAssetRequest) (*tapsdk.AssetTransfer, error) {

	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	s, err := c.newAssetSend(ctx, req)
	if err != nil {
		return nil, err
	}

	var txid chainhash.Hash
	packet, err := s.builder.Execute(ctx)
	switch {
	case err == nil:
		var anchorTx wire.MsgTx
		err := anchorTx.Deserialize(
			bytes.NewReader(packet.AnchorTransaction),
		)
		if err != nil {
			return nil, fmt.Errorf("decode anchor transaction: %w",
				err)
		}
		txid = anchorTx.TxHash()

	default:
		recorded, lookupErr := c.recorded(ctx, s)

		// A failed lookup keeps the inputs leased until the leases
		// expire, since the transfer may be recorded.
		if lookupErr != nil {
			return nil, err
		}
		if !recorded {
			c.release(ctx, s)

			return nil, err
		}

		c.engine.log.Infof("Broadcasting transfer %v again: %v",
			*s.signed, err)
		txid = *s.signed
	}

	// The send stands once the engine recorded it, so a caller's context
	// that ended with the broadcast does not fail the lookup.
	lookupCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx), c.rpcTimeout,
	)
	defer cancel()

	transfers, err := c.ListTransfers(
		lookupCtx, &tapsdk.ListTransfersRequest{
			AnchorTxid: txid.String(),
		},
	)
	if err != nil {
		return nil, err
	}
	if len(transfers) != 1 {
		return nil, fmt.Errorf("transfer %v is not recorded", txid)
	}

	return transfers[0], nil
}

// EstimateSend prepares a send as SendAsset does, up to the funded anchor
// transaction, and reports its cost. It then releases the inputs of the host
// wallet, and records no transfer and publishes nothing. Like a send, it
// derives and stores the keys of the change and has the Signer sign the
// virtual transactions, so a host estimates once a user chose an amount, not
// on every edit. SendAsset funds the transaction again, so its fee differs
// when the host wallet selects other inputs. An error of the host wallet,
// such as too few funds, is returned wrapped.
func (c *Client) EstimateSend(ctx context.Context,
	req *tapsdk.SendAssetRequest) (*SendEstimate, error) {

	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	s, err := c.newAssetSend(ctx, req)
	if err != nil {
		return nil, err
	}
	defer c.release(ctx, s)

	if _, err := s.builder.Fund(ctx); err != nil {
		return nil, err
	}
	if _, err := s.builder.Sign(ctx); err != nil {
		return nil, err
	}
	committed, err := s.builder.Commit(ctx)
	if err != nil {
		return nil, err
	}

	return estimateSend(committed, s.feeRate)
}

// assetSend is a send of SendAsset or EstimateSend.
type assetSend struct {
	wallet  AnchorWallet
	feeRate tapsdk.FeeRate
	builder *tapsdk.TxBuilder

	// funded is the transaction the host wallet funded, which holds the
	// inputs it leased.
	funded *psbt.Packet

	// signed is the ID of the anchor transaction once the host wallet
	// signed it.
	signed *chainhash.Hash
}

// newAssetSend prepares a send to the recipients of a request at the fee rate
// it asks for, or the rate the host wallet estimates.
func (c *Client) newAssetSend(ctx context.Context,
	req *tapsdk.SendAssetRequest) (*assetSend, error) {

	if c.anchorWallet == nil {
		return nil, errNoAnchorWallet
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument,
			"missing send request")
	}

	feeRate := req.FeeRate
	if feeRate.IsZero() {
		var err error
		feeRate, err = c.anchorWallet.EstimateFeeRate(
			ctx, tapsend.SendConfTarget,
		)
		if err != nil {
			return nil, fmt.Errorf("estimate fee rate: %w", err)
		}
	}

	s := &assetSend{
		wallet:  c.anchorWallet,
		feeRate: feeRate,
	}
	s.builder = tapsdk.NewWallet(c, c.network).NewTxBuilder().
		SetRecipients(req.Recipients).
		SetFeeRate(feeRate).
		SetAnchorFunder(s.fund).
		SetAnchorSigner(s.sign).
		SetSignAnchorInputs(true).
		SetLabel(req.Label)

	return s, nil
}

// fund has the host wallet fund the anchor transaction template, whose inputs
// are the asset anchors, at the fee rate of the send.
func (s *assetSend) fund(ctx context.Context, rawTemplate []byte,
	feeRate tapsdk.FeeRate) ([]byte, error) {

	template, err := psbt.NewFromRawBytes(
		bytes.NewReader(rawTemplate), false,
	)
	if err != nil {
		return nil, fmt.Errorf("decode anchor template: %w", err)
	}
	funding, credit, err := fundingTemplate(template, feeRate)
	if err != nil {
		return nil, err
	}
	values := make([]int64, 0, len(funding.UnsignedTx.TxOut))
	for _, txOut := range funding.UnsignedTx.TxOut {
		values = append(values, txOut.Value)
	}

	changeIndex, err := s.wallet.FundAnchor(ctx, funding, feeRate)
	if err != nil {
		return nil, fmt.Errorf("fund anchor transaction: %w", err)
	}
	s.funded = funding

	anchorPkt, err := arrangeFunded(
		template, funding, values, changeIndex, credit,
	)
	if err != nil {
		return nil, err
	}

	return fn.Serialize(anchorPkt)
}

// fundingTemplate returns the outputs of an anchor transaction template for
// the host wallet to fund, which cannot fund a transaction with inputs it
// does not hold. The value of the asset anchors, less the fee for the weight
// they add, comes off the outputs first, down to dust. It returns the value
// left over, which goes to the change of the host wallet.
func fundingTemplate(template *psbt.Packet,
	feeRate tapsdk.FeeRate) (*psbt.Packet, int64, error) {

	var anchorValue int64
	for idx, pIn := range template.Inputs {
		if pIn.WitnessUtxo == nil {
			return nil, 0, fmt.Errorf("anchor input %d has no "+
				"witness UTXO", idx)
		}
		anchorValue += pIn.WitnessUtxo.Value
	}

	anchorWeight := uint64(len(template.Inputs)) * anchorInputWeight
	satPerKWeight := feeRate.SatPerKWeight()
	if anchorWeight > 0 && satPerKWeight > math.MaxInt64/anchorWeight {
		return nil, 0, fmt.Errorf("fee rate %v is too high", feeRate)
	}
	anchorFee := int64((satPerKWeight*anchorWeight + 999) / 1000)

	templateTx := template.UnsignedTx
	if len(templateTx.TxOut) == 0 {
		return nil, 0, fmt.Errorf("anchor template has no outputs")
	}
	values := make([]int64, len(templateTx.TxOut))
	for idx, txOut := range templateTx.TxOut {
		values[idx] = txOut.Value
	}

	// Anchors worth less than their fee leave the rest to the host
	// wallet.
	credit := anchorValue - anchorFee
	if credit < 0 {
		values[0] -= credit
		credit = 0
	}
	for idx := range values {
		take := min(credit, values[idx]-anchorDustFloor)
		if take > 0 {
			values[idx] -= take
			credit -= take
		}
	}

	tx := wire.NewMsgTx(templateTx.Version)
	tx.LockTime = templateTx.LockTime
	for idx, txOut := range templateTx.TxOut {
		tx.AddTxOut(&wire.TxOut{
			Value:    values[idx],
			PkScript: slices.Clone(txOut.PkScript),
		})
	}
	funding, err := psbt.NewFromUnsignedTx(tx)
	if err != nil {
		return nil, 0, fmt.Errorf("make funding template: %w", err)
	}

	return funding, credit, nil
}

// arrangeFunded lays out the anchor transaction from the template and the
// host wallet's funding of its outputs: the asset anchors ahead of the inputs
// of the host wallet, and the outputs at their full values ahead of the
// change, which also takes the value left over from the anchors. Without a
// change output that value goes to the fee.
func arrangeFunded(template, funded *psbt.Packet, values []int64,
	changeIndex int32, credit int64) (*psbt.Packet, error) {

	templateTx, fundedTx := template.UnsignedTx, funded.UnsignedTx
	wantOutputs := len(templateTx.TxOut)
	if changeIndex >= 0 {
		wantOutputs++
	}
	switch {
	case changeIndex < -1:
		return nil, fmt.Errorf("host wallet returned change output "+
			"%d", changeIndex)

	case len(funded.Outputs) != len(fundedTx.TxOut):
		return nil, fmt.Errorf("host wallet returned %d outputs with "+
			"%d PSBT outputs", len(fundedTx.TxOut),
			len(funded.Outputs))

	case len(fundedTx.TxOut) != wantOutputs ||
		changeIndex >= int32(len(fundedTx.TxOut)):

		return nil, fmt.Errorf("host wallet changed the anchor " +
			"outputs")
	}

	// The host wallet may reorder the outputs it funded, but must keep
	// their values: the engine restores the template's own values, so a
	// value moved into the change would come out of the fee.
	kept := make([]int64, 0, len(values))
	for idx, txOut := range fundedTx.TxOut {
		if int32(idx) == changeIndex {
			continue
		}
		templated := slices.ContainsFunc(
			templateTx.TxOut, func(out *wire.TxOut) bool {
				return bytes.Equal(out.PkScript, txOut.PkScript)
			},
		)
		if !templated {
			return nil, fmt.Errorf("host wallet changed the "+
				"anchor output %d", idx)
		}
		kept = append(kept, txOut.Value)
	}
	slices.Sort(kept)
	if !slices.Equal(kept, slices.Sorted(slices.Values(values))) {
		return nil, fmt.Errorf("host wallet changed the value of an " +
			"anchor output")
	}

	if len(fundedTx.TxIn) == 0 ||
		len(funded.Inputs) != len(fundedTx.TxIn) {

		return nil, fmt.Errorf("host wallet added no inputs")
	}
	spent := make(map[wire.OutPoint]struct{}, len(templateTx.TxIn))
	for _, txIn := range templateTx.TxIn {
		spent[txIn.PreviousOutPoint] = struct{}{}
	}
	for idx, txIn := range fundedTx.TxIn {
		if _, ok := spent[txIn.PreviousOutPoint]; ok {
			return nil, fmt.Errorf("host wallet input %d spends "+
				"%v twice", idx, txIn.PreviousOutPoint)
		}
		spent[txIn.PreviousOutPoint] = struct{}{}
	}

	tx := wire.NewMsgTx(fundedTx.Version)
	tx.LockTime = fundedTx.LockTime
	inputs := slices.Clone(template.Inputs)
	for _, txIn := range templateTx.TxIn {
		tx.AddTxIn(&wire.TxIn{
			PreviousOutPoint: txIn.PreviousOutPoint,
			Sequence:         txIn.Sequence,
		})
	}
	for idx, txIn := range fundedTx.TxIn {
		utxo := funded.Inputs[idx].WitnessUtxo
		if utxo == nil {
			return nil, fmt.Errorf("host wallet input %d has no "+
				"witness UTXO", idx)
		}
		if !nativeSegWit(utxo.PkScript) {
			return nil, fmt.Errorf("host wallet input %d is not "+
				"native SegWit", idx)
		}
		tx.AddTxIn(&wire.TxIn{
			PreviousOutPoint: txIn.PreviousOutPoint,
			Sequence:         txIn.Sequence,
		})
		inputs = append(inputs, funded.Inputs[idx])
	}

	outputs := slices.Clone(template.Outputs)
	for _, txOut := range templateTx.TxOut {
		tx.AddTxOut(&wire.TxOut{
			Value:    txOut.Value,
			PkScript: slices.Clone(txOut.PkScript),
		})
	}
	if changeIndex >= 0 {
		change := fundedTx.TxOut[changeIndex]
		tx.AddTxOut(&wire.TxOut{
			Value:    change.Value + credit,
			PkScript: slices.Clone(change.PkScript),
		})
		outputs = append(outputs, funded.Outputs[changeIndex])
	}

	anchorPkt, err := psbt.NewFromUnsignedTx(tx)
	if err != nil {
		return nil, fmt.Errorf("make anchor transaction: %w", err)
	}
	anchorPkt.Inputs = inputs
	anchorPkt.Outputs = outputs

	return anchorPkt, nil
}

// nativeSegWit reports whether spending pkScript leaves the ID of a
// transaction unchanged, because the spend is signed in the witness alone.
func nativeSegWit(pkScript []byte) bool {
	return txscript.IsPayToWitnessPubKeyHash(pkScript) ||
		txscript.IsPayToWitnessScriptHash(pkScript) ||
		txscript.IsPayToTaproot(pkScript)
}

// sign has the host wallet sign its inputs of the committed anchor
// transaction.
func (s *assetSend) sign(ctx context.Context, anchor []byte) ([]byte,
	error) {

	pkt, err := psbt.NewFromRawBytes(bytes.NewReader(anchor), false)
	if err != nil {
		return nil, fmt.Errorf("decode anchor transaction: %w", err)
	}

	// The engine can record only the committed transaction, since the
	// builder refuses one the signer changed.
	txid := pkt.UnsignedTx.TxHash()
	if err := s.wallet.SignAnchor(ctx, pkt); err != nil {
		return nil, fmt.Errorf("sign anchor transaction: %w", err)
	}
	s.signed = &txid

	return fn.Serialize(pkt)
}

// recorded reports whether the engine recorded the transfer of a send, which
// it then broadcasts again until it confirms. A send the host wallet did not
// sign never reached the engine's record.
func (c *Client) recorded(ctx context.Context, s *assetSend) (bool, error) {
	if s.signed == nil {
		return false, nil
	}

	ctx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx), c.rpcTimeout,
	)
	defer cancel()

	transfers, err := c.engine.store.ListTransfers(ctx, s.signed)
	if err != nil {
		return false, err
	}

	return len(transfers) > 0, nil
}

// release releases the inputs the host wallet added to the anchor
// transaction of a send.
func (c *Client) release(ctx context.Context, s *assetSend) {
	if s.funded == nil {
		return
	}

	ctx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx), c.rpcTimeout,
	)
	defer cancel()

	if err := s.wallet.ReleaseAnchor(ctx, s.funded); err != nil {
		c.engine.log.Errorf("Releasing the inputs of anchor "+
			"transaction %v: %v", s.funded.UnsignedTx.TxHash(), err)
	}
}

// estimateSend reports the cost of a committed send.
func estimateSend(committed *tapsdk.CommittedTransfer,
	feeRate tapsdk.FeeRate) (*SendEstimate, error) {

	pkt, err := psbt.NewFromRawBytes(
		bytes.NewReader(committed.AnchorPsbt), false,
	)
	if err != nil {
		return nil, fmt.Errorf("decode anchor transaction: %w", err)
	}
	fee, err := pkt.GetTxFee()
	if err != nil {
		return nil, fmt.Errorf("anchor transaction fee: %w", err)
	}
	packets, err := decodeVirtualPackets(committed.VirtualPsbts)
	if err != nil {
		return nil, err
	}

	var (
		paid      = make(map[uint32]struct{})
		recipient int64
	)
	for _, vPkt := range packets {
		for _, vOut := range vPkt.Outputs {
			idx := vOut.AnchorOutputIndex
			if vOut.Address == nil {
				continue
			}
			if _, ok := paid[idx]; ok {
				continue
			}
			if int(idx) >= len(pkt.UnsignedTx.TxOut) {
				return nil, fmt.Errorf("anchor output %d is "+
					"missing", idx)
			}

			paid[idx] = struct{}{}
			recipient += pkt.UnsignedTx.TxOut[idx].Value
		}
	}

	return &SendEstimate{
		FeeRate:              feeRate,
		ChainFee:             int64(fee),
		RecipientAnchorValue: recipient,
	}, nil
}
