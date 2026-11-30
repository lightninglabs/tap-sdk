package embedded

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	tapsdk "github.com/lightninglabs/tap-sdk"
	"github.com/lightninglabs/taproot-assets/tapsend"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// testAnchorVSize is the size the test wallet pays a fee for.
const testAnchorVSize = 300

// errNoCoins is returned by a test wallet without a coin to spend.
var errNoCoins = errors.New("no coin to fund the anchor transaction")

// testAnchorWallet pays for anchor transactions with coins of its own.
type testAnchorWallet struct {
	t *testing.T

	mu          sync.Mutex
	coins       []*fundingInput
	leased      map[wire.OutPoint]bool
	released    []wire.OutPoint
	feeRate     tapsdk.FeeRate
	confTargets []uint32
	signErr     error
}

// newTestAnchorWallet returns a wallet with a coin for every seed, which
// estimates a fee rate of 2 sat/vB.
func newTestAnchorWallet(t *testing.T, seeds ...byte) *testAnchorWallet {
	t.Helper()

	feeRate, err := tapsdk.NewFeeRateSatPerVByte(2)
	require.NoError(t, err)

	w := &testAnchorWallet{
		t:       t,
		leased:  make(map[wire.OutPoint]bool),
		feeRate: feeRate,
	}
	for _, seed := range seeds {
		w.coins = append(w.coins, newFundingInput(t, seed, 100_000))
	}

	return w
}

// EstimateFeeRate returns the wallet's fee rate.
func (w *testAnchorWallet) EstimateFeeRate(_ context.Context,
	confTarget uint32) (tapsdk.FeeRate, error) {

	w.mu.Lock()
	defer w.mu.Unlock()

	w.confTargets = append(w.confTargets, confTarget)

	return w.feeRate, nil
}

// FundAnchor adds the first coin that is not leased and a change output.
func (w *testAnchorWallet) FundAnchor(_ context.Context, pkt *psbt.Packet,
	feeRate tapsdk.FeeRate) (int32, error) {

	w.mu.Lock()
	defer w.mu.Unlock()

	idx := slices.IndexFunc(w.coins, func(coin *fundingInput) bool {
		return !w.leased[coin.outpoint]
	})
	if idx < 0 {
		return 0, errNoCoins
	}
	coin := w.coins[idx]

	pkt.UnsignedTx.AddTxIn(wire.NewTxIn(&coin.outpoint, nil, nil))
	pkt.Inputs = append(pkt.Inputs, psbt.PInput{WitnessUtxo: coin.txOut})

	change := -int64(feeRate.SatPerVByteCeil()) * testAnchorVSize
	for _, input := range pkt.Inputs {
		change += input.WitnessUtxo.Value
	}
	for _, txOut := range pkt.UnsignedTx.TxOut {
		change -= txOut.Value
	}
	pkt.UnsignedTx.AddTxOut(&wire.TxOut{
		Value:    change,
		PkScript: coin.txOut.PkScript,
	})
	pkt.Outputs = append(pkt.Outputs, psbt.POutput{
		TaprootInternalKey: schnorr.SerializePubKey(
			coin.privKey.PubKey(),
		),
	})
	w.leased[coin.outpoint] = true

	return int32(len(pkt.UnsignedTx.TxOut) - 1), nil
}

// SignAnchor signs the inputs that spend coins of the wallet.
func (w *testAnchorWallet) SignAnchor(_ context.Context,
	pkt *psbt.Packet) error {

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.signErr != nil {
		return w.signErr
	}
	for _, coin := range w.coins {
		if spends(pkt, coin.outpoint) {
			coin.sign(w.t, pkt)
		}
	}

	return nil
}

// ReleaseAnchor ends the leases on the coins a transaction spends.
func (w *testAnchorWallet) ReleaseAnchor(_ context.Context,
	pkt *psbt.Packet) error {

	w.mu.Lock()
	defer w.mu.Unlock()

	for _, txIn := range pkt.UnsignedTx.TxIn {
		if w.leased[txIn.PreviousOutPoint] {
			delete(w.leased, txIn.PreviousOutPoint)
			w.released = append(
				w.released, txIn.PreviousOutPoint,
			)
		}
	}

	return nil
}

// leases returns the coins that are leased, and those that were released.
func (w *testAnchorWallet) leases() ([]wire.OutPoint, []wire.OutPoint) {
	w.mu.Lock()
	defer w.mu.Unlock()

	var leased []wire.OutPoint
	for _, coin := range w.coins {
		if w.leased[coin.outpoint] {
			leased = append(leased, coin.outpoint)
		}
	}

	return leased, slices.Clone(w.released)
}

// spends reports whether a transaction spends an outpoint.
func spends(pkt *psbt.Packet, outpoint wire.OutPoint) bool {
	return slices.ContainsFunc(
		pkt.UnsignedTx.TxIn, func(in *wire.TxIn) bool {
			return in.PreviousOutPoint == outpoint
		},
	)
}

// newWalletSendHarness returns a sender whose anchor transactions a test
// wallet pays for, and a recipient.
func newWalletSendHarness(t *testing.T, seeds ...byte) (*testHarness,
	*testHarness, *testAnchorWallet) {

	t.Helper()

	sender, recipient := newSendHarness(t)
	anchorWallet := newTestAnchorWallet(t, seeds...)
	sender.sending.Wallet = anchorWallet
	sender.restart()

	return sender, recipient, anchorWallet
}

// sendRequest returns a request that pays amount units to an address.
func sendRequest(addr string, amount uint64,
	feeRate tapsdk.FeeRate) *tapsdk.SendAssetRequest {

	return &tapsdk.SendAssetRequest{
		Recipients: []tapsdk.Recipient{
			tapsdk.RecipientWithAmount(addr, amount),
		},
		FeeRate: feeRate,
	}
}

// TestSendAsset pays an address with Wallet.Send: the host wallet funds and
// signs the anchor transaction at the fee rate it estimates, the engine
// publishes it, and the recipient receives the units once it confirms.
func TestSendAsset(t *testing.T) {
	sender, recipient, anchorWallet := newWalletSendHarness(t, 0x40)
	ctx := t.Context()

	_, addr := recipient.newReceivingAddress(sender, "send-asset", nil)
	transfer, err := sender.wallet.Send(
		ctx, addr.Encoded, tapsdk.WithAmount(300),
		tapsdk.WithLabel("send-asset"),
	)
	require.NoError(t, err)
	require.Equal(t, "send-asset", transfer.Label)

	// The fee covers the host wallet's size and the weight of the asset
	// anchor, 230 weight units at 500 sat/kw.
	require.EqualValues(
		t, 2*testAnchorVSize+115, transfer.AnchorTxChainFees,
	)
	require.Equal(
		t, []uint32{tapsend.SendConfTarget}, anchorWallet.confTargets,
	)

	// The recipient's output holds the units sent, and the change is the
	// wallet's own.
	var sent, kept uint64
	for _, out := range transfer.Outputs {
		if out.ScriptKeyIsLocal {
			kept += out.Amount
		} else {
			sent += out.Amount
		}
	}
	require.EqualValues(t, 300, sent)
	require.EqualValues(t, receivedUnits-300, kept)

	// The anchor transaction spends the coin, so its lease stays.
	leased, released := anchorWallet.leases()
	require.Equal(
		t, []wire.OutPoint{anchorWallet.coins[0].outpoint}, leased,
	)
	require.Empty(t, released)

	txid, err := chainhash.NewHashFromStr(transfer.AnchorTxid)
	require.NoError(t, err)
	sender.chain.mine(t)
	sender.waitTransfer(*txid, TransferConfirmed)
	sender.waitDelivered(*txid)

	recipient.requireReceived(300)
	require.EqualValues(t, receivedUnits-300, sender.ownedUnits())
}

// TestEstimateSend reports the fee of a send and the value of the recipient's
// anchor output, records and publishes nothing, and releases the coin of the
// host wallet. A send at the same fee rate then pays that fee.
func TestEstimateSend(t *testing.T) {
	sender, recipient, anchorWallet := newWalletSendHarness(t, 0x41)
	ctx := t.Context()

	_, addr := recipient.newReceivingAddress(sender, "estimate", nil)
	feeRate, err := tapsdk.NewFeeRateSatPerVByte(5)
	require.NoError(t, err)
	req := sendRequest(addr.Encoded, 300, feeRate)

	estimate, err := sender.client.EstimateSend(ctx, req)
	require.NoError(t, err)
	require.Equal(t, &SendEstimate{
		FeeRate:              feeRate,
		ChainFee:             5*testAnchorVSize + 288,
		RecipientAnchorValue: int64(tapsend.DummyAmtSats),
	}, estimate)
	require.Empty(t, anchorWallet.confTargets)

	leased, released := anchorWallet.leases()
	require.Empty(t, leased)
	require.Equal(
		t, []wire.OutPoint{anchorWallet.coins[0].outpoint}, released,
	)
	transfers, err := sender.store.ListTransfers(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, transfers)
	sender.chain.mu.Lock()
	require.Empty(t, sender.chain.mempool)
	sender.chain.mu.Unlock()

	transfer, err := sender.client.SendAsset(ctx, req)
	require.NoError(t, err)
	require.Equal(t, estimate.ChainFee, transfer.AnchorTxChainFees)
}

// TestSendAssetReleases releases the coin of the host wallet when a send fails
// before the engine records it. A send whose broadcast fails after the engine
// recorded it returns the recorded transfer and keeps the coin leased.
func TestSendAssetReleases(t *testing.T) {
	sender, recipient, anchorWallet := newWalletSendHarness(t, 0x42)
	ctx := t.Context()
	coin := anchorWallet.coins[0].outpoint

	_, addr := recipient.newReceivingAddress(sender, "release", nil)
	req := sendRequest(addr.Encoded, 300, tapsdk.FeeRate{})

	// The host wallet fails to sign.
	signErr := errors.New("signer offline")
	anchorWallet.mu.Lock()
	anchorWallet.signErr = signErr
	anchorWallet.mu.Unlock()

	_, err := sender.client.SendAsset(ctx, req)
	require.ErrorIs(t, err, signErr)
	leased, released := anchorWallet.leases()
	require.Empty(t, leased)
	require.Equal(t, []wire.OutPoint{coin}, released)
	transfers, err := sender.store.ListTransfers(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, transfers)

	// The caller's context ends as the engine broadcasts the transfer it
	// recorded. The send stands, and the engine publishes it again after
	// a restart.
	anchorWallet.mu.Lock()
	anchorWallet.signErr = nil
	anchorWallet.mu.Unlock()
	sendCtx, cancelSend := context.WithCancel(ctx)
	defer cancelSend()
	sender.chain.mu.Lock()
	sender.chain.onPublish = cancelSend
	sender.chain.publishErr = context.Canceled
	sender.chain.mu.Unlock()

	sent, err := sender.client.SendAsset(sendCtx, req)
	require.NoError(t, err)
	leased, released = anchorWallet.leases()
	require.Equal(t, []wire.OutPoint{coin}, leased)
	require.Len(t, released, 1)

	transfers, err = sender.store.ListTransfers(ctx, nil)
	require.NoError(t, err)
	require.Len(t, transfers, 1)
	require.Equal(t, TransferPending, transfers[0].State)
	require.Equal(t, transfers[0].AnchorTxid.String(), sent.AnchorTxid)

	sender.chain.mu.Lock()
	sender.chain.onPublish = nil
	sender.chain.publishErr = nil
	sender.chain.mu.Unlock()
	sender.restart()
	require.Eventually(t, func() bool {
		sender.chain.mu.Lock()
		defer sender.chain.mu.Unlock()

		return len(sender.chain.mempool) == 1
	}, 10*time.Second, 10*time.Millisecond)

	sender.chain.mine(t)
	sender.waitTransfer(transfers[0].AnchorTxid, TransferConfirmed)
	sender.waitDelivered(transfers[0].AnchorTxid)
	recipient.requireReceived(300)

	// Without a coin the send fails before anything is leased.
	_, err = sender.client.SendAsset(ctx, req)
	require.ErrorIs(t, err, errNoCoins)
	_, released = anchorWallet.leases()
	require.Len(t, released, 1)
}

// TestSendAssetNeedsWallet refuses SendAsset and EstimateSend when the host
// set no AnchorWallet.
func TestSendAssetNeedsWallet(t *testing.T) {
	sender, recipient := newSendHarness(t)
	ctx := t.Context()

	_, addr := recipient.newReceivingAddress(sender, "no-wallet", nil)
	req := sendRequest(addr.Encoded, 300, tapsdk.FeeRate{})

	_, err := sender.client.SendAsset(ctx, req)
	require.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = sender.client.EstimateSend(ctx, req)
	require.Equal(t, codes.Unimplemented, status.Code(err))
}

// testTemplate returns an anchor transaction template that spends anchors of
// the given values and has outputs of the given values.
func testTemplate(t *testing.T, anchors, outputs []int64) *psbt.Packet {
	t.Helper()

	script := newFundingInput(t, 0x50, 0).txOut.PkScript
	tx := wire.NewMsgTx(2)
	for idx := range anchors {
		tx.AddTxIn(wire.NewTxIn(
			&wire.OutPoint{Index: uint32(idx)}, nil, nil,
		))
	}
	for _, value := range outputs {
		tx.AddTxOut(&wire.TxOut{Value: value, PkScript: script})
	}
	pkt, err := psbt.NewFromUnsignedTx(tx)
	require.NoError(t, err)
	for idx, value := range anchors {
		pkt.Inputs[idx].WitnessUtxo = &wire.TxOut{
			Value: value, PkScript: script,
		}
	}

	return pkt
}

// TestFundingTemplate moves the value of the asset anchors, less the fee for
// their weight, off the outputs the host wallet funds, down to dust, and
// returns what is left for the change.
func TestFundingTemplate(t *testing.T) {
	// At 2 sat/vB an anchor costs 115 satoshis.
	feeRate, err := tapsdk.NewFeeRateSatPerVByte(2)
	require.NoError(t, err)

	tests := []struct {
		name        string
		anchors     []int64
		outputs     []int64
		wantOutputs []int64
		wantCredit  int64
	}{{
		name:        "one anchor",
		anchors:     []int64{1_000},
		outputs:     []int64{1_000, 1_000},
		wantOutputs: []int64{330, 785},
	}, {
		name:        "value left for the change",
		anchors:     []int64{1_000, 1_000, 1_000},
		outputs:     []int64{1_000},
		wantOutputs: []int64{330},
		wantCredit:  3_000 - 3*115 - 670,
	}, {
		name:        "anchor worth less than its fee",
		anchors:     []int64{100},
		outputs:     []int64{1_000, 1_000},
		wantOutputs: []int64{1_015, 1_000},
	}}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			template := testTemplate(t, tc.anchors, tc.outputs)

			funding, credit, err := fundingTemplate(
				template, feeRate,
			)
			require.NoError(t, err)
			require.Equal(t, tc.wantCredit, credit)
			require.Empty(t, funding.UnsignedTx.TxIn)

			var values []int64
			for _, txOut := range funding.UnsignedTx.TxOut {
				values = append(values, txOut.Value)
			}
			require.Equal(t, tc.wantOutputs, values)
		})
	}
}

// TestArrangeFunded puts the asset anchors ahead of the inputs of the host
// wallet and the outputs at their full values ahead of the change, and
// refuses a funding that changed the outputs or spends an input whose
// signature would change the transaction ID.
func TestArrangeFunded(t *testing.T) {
	feeRate, err := tapsdk.NewFeeRateSatPerVByte(2)
	require.NoError(t, err)

	template := testTemplate(t, []int64{1_000}, []int64{1_000, 1_000})
	coin := newFundingInput(t, 0x51, 10_000)

	// fund adds the coin and puts the change first, paying 300 satoshis
	// for what the host wallet adds. It returns the values of the outputs
	// the host wallet was asked to fund.
	fund := func(pkScript []byte) (*psbt.Packet, []int64, int64) {
		funding, credit, err := fundingTemplate(template, feeRate)
		require.NoError(t, err)

		tx := funding.UnsignedTx
		var values []int64
		for _, txOut := range tx.TxOut {
			values = append(values, txOut.Value)
		}
		tx.AddTxIn(wire.NewTxIn(&coin.outpoint, nil, nil))
		funding.Inputs = append(funding.Inputs, psbt.PInput{
			WitnessUtxo: &wire.TxOut{
				Value: coin.txOut.Value, PkScript: pkScript,
			},
		})
		change := coin.txOut.Value - 300
		for _, txOut := range tx.TxOut {
			change -= txOut.Value
		}
		tx.TxOut = append([]*wire.TxOut{{
			Value: change, PkScript: coin.txOut.PkScript,
		}}, tx.TxOut...)
		funding.Outputs = append(
			[]psbt.POutput{{}}, funding.Outputs...,
		)

		return funding, values, credit
	}

	funded, values, credit := fund(coin.txOut.PkScript)
	anchorPkt, err := arrangeFunded(template, funded, values, 0, credit)
	require.NoError(t, err)
	require.Equal(
		t, []wire.OutPoint{{Index: 0}, coin.outpoint},
		[]wire.OutPoint{
			anchorPkt.UnsignedTx.TxIn[0].PreviousOutPoint,
			anchorPkt.UnsignedTx.TxIn[1].PreviousOutPoint,
		},
	)
	require.EqualValues(t, 1_000, anchorPkt.UnsignedTx.TxOut[0].Value)
	require.EqualValues(t, 1_000, anchorPkt.UnsignedTx.TxOut[1].Value)
	require.Equal(
		t, coin.txOut.PkScript, anchorPkt.UnsignedTx.TxOut[2].PkScript,
	)
	fee, err := anchorPkt.GetTxFee()
	require.NoError(t, err)
	require.EqualValues(t, 300+115, fee)

	p2sh, err := txscript.NewScriptBuilder().
		AddOp(txscript.OP_HASH160).
		AddData(make([]byte, 20)).
		AddOp(txscript.OP_EQUAL).
		Script()
	require.NoError(t, err)

	tests := []struct {
		name        string
		pkScript    []byte
		change      func(funded *psbt.Packet)
		changeIndex int32
		wantErr     string
	}{{
		// A change output the host wallet does not report is an
		// output it added.
		name:        "unreported change",
		changeIndex: -1,
		wantErr:     "changed the anchor outputs",
	}, {
		name:        "invalid change index",
		changeIndex: -2,
		wantErr:     "returned change output -2",
	}, {
		name: "value moved into the change",
		change: func(funded *psbt.Packet) {
			funded.UnsignedTx.TxOut[1].Value -= 100
			funded.UnsignedTx.TxOut[0].Value += 100
		},
		wantErr: "changed the value of an anchor output",
	}, {
		name: "missing PSBT output",
		change: func(funded *psbt.Packet) {
			funded.Outputs = funded.Outputs[1:]
		},
		wantErr: "PSBT outputs",
	}, {
		name: "anchor spent twice",
		change: func(funded *psbt.Packet) {
			funded.UnsignedTx.TxIn[0].PreviousOutPoint =
				wire.OutPoint{Index: 0}
		},
		wantErr: "twice",
	}, {
		// A nested SegWit coin gains a signature script.
		name:     "nested SegWit coin",
		pkScript: p2sh,
		wantErr:  "is not native SegWit",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pkScript := coin.txOut.PkScript
			if tc.pkScript != nil {
				pkScript = tc.pkScript
			}
			funded, values, credit := fund(pkScript)
			if tc.change != nil {
				tc.change(funded)
			}

			_, err := arrangeFunded(
				template, funded, values, tc.changeIndex,
				credit,
			)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// TestPublishVerifiesAnchorTx refuses to record a transfer whose anchor
// transaction the network would refuse, or to which the proofs of its
// outputs do not commit, and leaves the asset inputs spendable.
func TestPublishVerifiesAnchorTx(t *testing.T) {
	tests := []struct {
		name    string
		change  func(pkt *psbt.Packet)
		wantErr string
	}{{
		name: "invalid witness",
		change: func(pkt *psbt.Packet) {
			last := &pkt.Inputs[len(pkt.Inputs)-1]
			witness := bytes.Clone(last.FinalScriptWitness)
			witness[len(witness)-1] ^= 0x01
			last.FinalScriptWitness = witness
		},
		wantErr: "does not verify",
	}, {
		name: "changed transaction",
		change: func(pkt *psbt.Packet) {
			pkt.UnsignedTx.TxOut[0].Value++
		},
		wantErr: "commits to anchor transaction",
	}, {
		name: "input spent twice",
		change: func(pkt *psbt.Packet) {
			last := len(pkt.Inputs) - 1
			pkt.UnsignedTx.AddTxIn(wire.NewTxIn(
				&pkt.UnsignedTx.TxIn[last].PreviousOutPoint,
				nil, nil,
			))
			pkt.Inputs = append(pkt.Inputs, pkt.Inputs[last])
		},
		wantErr: "anchor transaction spends",
	}, {
		name: "negative output",
		change: func(pkt *psbt.Packet) {
			pkt.UnsignedTx.TxOut[0].Value = -1
		},
		wantErr: "outside the money range",
	}}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sender, recipient := newSendHarness(t)
			ctx := t.Context()

			_, addr := recipient.newReceivingAddress(
				sender, "verify", nil,
			)
			funded, _, _ := sender.fundSend(addr.Encoded, 300)
			committed := sender.commitSend(funded, 1)

			pkt, err := psbt.NewFromRawBytes(
				bytes.NewReader(committed.request.AnchorPsbt),
				false,
			)
			require.NoError(t, err)
			tc.change(pkt)
			var changed bytes.Buffer
			require.NoError(t, pkt.Serialize(&changed))
			committed.request.AnchorPsbt = changed.Bytes()

			_, err = sender.client.PublishAndLogTransferWithRequest(
				ctx, committed.request,
			)
			require.Equal(
				t, codes.InvalidArgument, status.Code(err),
			)
			require.ErrorContains(t, err, tc.wantErr)

			transfers, err := sender.store.ListTransfers(ctx, nil)
			require.NoError(t, err)
			require.Empty(t, transfers)
			require.EqualValues(
				t, receivedUnits, sender.ownedUnits(),
			)
		})
	}
}
