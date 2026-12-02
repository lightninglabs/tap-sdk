package embedded

import (
	"context"
	"fmt"

	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/lightninglabs/tap-sdk/customanchor"
	"github.com/lightningnetwork/lnd/input"
)

// SignSingleInputSigHashNone produces a 1-item, 65-byte Taproot key-path
// SIGHASH_NONE witness authorizing a 1-input virtual spend of the confirmed
// asset at the tip of proofFile, using the wallet's stored script key
// derivation and tweak.
//
// Security precondition: this method authorizes spending the asset leaf to any
// outputs because SIGHASH_NONE omits output commitments. Callers must verify
// that the confirmed anchor output carries the expected Bitcoin-level policy
// (for example, the Ark boarding internal key and composed tapscript merkle
// root) before calling this method.
func (c *Client) SignSingleInputSigHashNone(ctx context.Context,
	proofFile []byte) ([][]byte, error) {

	if c == nil || c.engine == nil {
		return nil, fmt.Errorf("embedded client is not initialized")
	}

	vTx, prevOut, scriptPubKey, err :=
		customanchor.SingleInputSigHashNoneVirtualTx(proofFile)
	if err != nil {
		return nil, err
	}

	tweaked, err := c.engine.fetchScriptKey(ctx, scriptPubKey)
	if err != nil {
		return nil, fmt.Errorf("fetch asset script key: %w", err)
	}
	if tweaked == nil {
		return nil, fmt.Errorf("asset script key has no derivation")
	}

	prevOutFetcher := txscript.NewCannedPrevOutputFetcher(
		prevOut.PkScript, prevOut.Value,
	)
	signMethod := input.TaprootKeySpendSignMethod
	if len(tweaked.Tweak) == 0 {
		signMethod = input.TaprootKeySpendBIP0086SignMethod
	}

	signDesc := &input.SignDescriptor{
		KeyDesc:           tweaked.RawKey,
		TapTweak:          tweaked.Tweak,
		Output:            prevOut,
		SigHashes:         txscript.NewTxSigHashes(vTx, prevOutFetcher),
		PrevOutputFetcher: prevOutFetcher,
		InputIndex:        0,
		HashType:          txscript.SigHashNone,
		SignMethod:        signMethod,
	}

	sig, err := c.engine.signer.SignOutputRaw(ctx, vTx, signDesc)
	if err != nil {
		return nil, fmt.Errorf("sign SIGHASH_NONE asset witness: %w",
			err)
	}

	witnessItem := append(sig.Serialize(), byte(txscript.SigHashNone))
	witness := [][]byte{witnessItem}

	// Self-verify against the canonical 1-input virtual transaction before
	// handing the witness to the caller.
	if err := customanchor.VerifySingleInputSigHashNoneWitness(
		proofFile, witness,
	); err != nil {
		return nil, fmt.Errorf("verify generated SIGHASH_NONE "+
			"witness: %w", err)
	}

	return witness, nil
}
