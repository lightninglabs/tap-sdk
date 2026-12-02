package customanchor

import (
	"context"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/lightninglabs/taproot-assets/asset"
	"github.com/lightninglabs/taproot-assets/commitment"
	"github.com/lightninglabs/taproot-assets/mssmt"
	"github.com/lightninglabs/taproot-assets/proof"
	"github.com/lightninglabs/taproot-assets/tapscript"
)

// EncodeTapscriptSibling encodes a TapscriptPlan into the serialized tapscript
// sibling preimage accepted by Taproot Assets V2 addresses and custom-anchor
// requests. Returns nil, nil when the plan carries no sibling.
func EncodeTapscriptSibling(plan TapscriptPlan) ([]byte, error) {
	if err := plan.Validate(); err != nil {
		return nil, err
	}

	preimage, err := customAnchorSibling(plan)
	if err != nil {
		return nil, err
	}
	if preimage == nil {
		return nil, nil
	}

	encoded, _, err := commitment.MaybeEncodeTapscriptPreimage(preimage)
	if err != nil {
		return nil, fmt.Errorf("encode tapscript sibling: %w", err)
	}

	return encoded, nil
}

// SingleInputSigHashNoneVirtualTx constructs the canonical 1-input virtual
// transaction and previous-output script used to sign or verify a pre-signed
// SIGHASH_NONE key-path witness for the asset tip of proofFile.
//
// Because the virtual transaction contains exactly this single input and
// SIGHASH_NONE omits outputs from the signature digest, a depositor can
// authorize spending the confirmed asset output before any batch output or
// round exists. The signature commits to this exact PrevID (anchor outpoint,
// asset ID, script key), asset leaf, and zero lock times, and cannot be
// replayed in a multi-input virtual packet.
func SingleInputSigHashNoneVirtualTx(proofFile []byte) (*wire.MsgTx,
	*wire.TxOut, *btcec.PublicKey, error) {

	if len(proofFile) == 0 {
		return nil, nil, nil, fmt.Errorf("proof file is required")
	}

	file, err := proof.DecodeFile(proofFile)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("decode proof file: %w", err)
	}
	tip, err := file.LastProof()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read last proof: %w", err)
	}

	return singleInputSigHashNoneVirtualTxFromTip(tip)
}

func singleInputSigHashNoneVirtualTxFromTip(tip *proof.Proof) (*wire.MsgTx,
	*wire.TxOut, *btcec.PublicKey, error) {

	if tip == nil {
		return nil, nil, nil, fmt.Errorf("proof tip is required")
	}
	if tip.Asset.Version != asset.V1 {
		return nil, nil, nil, fmt.Errorf("SIGHASH_NONE asset witness "+
			"requires asset version 1, got %d", tip.Asset.Version)
	}
	if tip.Asset.LockTime != 0 || tip.Asset.RelativeLockTime != 0 {
		return nil, nil, nil, fmt.Errorf("asset timelocks are not " +
			"supported for SIGHASH_NONE witnesses")
	}
	if tip.Asset.ScriptKey.PubKey == nil {
		return nil, nil, nil, fmt.Errorf("proof tip misses asset script key")
	}

	prevAsset := tip.Asset.Copy()
	prevID := asset.PrevID{
		OutPoint:  tip.OutPoint(),
		ID:        prevAsset.ID(),
		ScriptKey: asset.ToSerialized(prevAsset.ScriptKey.PubKey),
	}

	inputTree := mssmt.NewCompactedTree(mssmt.NewDefaultStore())
	leaf, err := prevAsset.Leaf()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build asset leaf: %w", err)
	}
	if _, err := inputTree.Insert(
		context.Background(), prevID.Hash(), leaf,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("insert asset leaf: %w", err)
	}
	treeRoot, err := inputTree.Root(context.Background())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("compute input tree root: %w",
			err)
	}

	vTx := wire.NewMsgTx(2)
	vTx.AddTxIn(wire.NewTxIn(asset.VirtualTxInPrevOut(treeRoot), nil, nil))
	// Placeholder output omitted from the SIGHASH_NONE digest.
	vTx.AddTxOut(wire.NewTxOut(0, nil))
	vTx = asset.VirtualTxWithInput(vTx, 0, 0, 0, nil)

	prevOutFetcher, err := tapscript.InputPrevOutFetcher(*prevAsset)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("derive virtual prevout: %w",
			err)
	}
	prevOut := prevOutFetcher.FetchPrevOutput(vTx.TxIn[0].PreviousOutPoint)
	if prevOut == nil {
		return nil, nil, nil, fmt.Errorf("missing virtual prevout")
	}

	return vTx, prevOut, prevAsset.ScriptKey.PubKey, nil
}

// VerifySingleInputSigHashNoneWitness checks that witness is a valid 1-item,
// 65-byte Taproot key-path Schnorr signature with SIGHASH_NONE authorizing a
// 1-input virtual spend of the asset at the tip of proofFile.
func VerifySingleInputSigHashNoneWitness(proofFile []byte,
	witness [][]byte) error {

	if len(witness) != 1 {
		return fmt.Errorf("SIGHASH_NONE witness must have 1 stack item, "+
			"got %d", len(witness))
	}
	rawSig := witness[0]
	if len(rawSig) != schnorr.SignatureSize+1 {
		return fmt.Errorf("SIGHASH_NONE witness item must be %d bytes, "+
			"got %d", schnorr.SignatureSize+1, len(rawSig))
	}
	if txscript.SigHashType(rawSig[schnorr.SignatureSize]) !=
		txscript.SigHashNone {

		return fmt.Errorf("witness sighash type is 0x%02x, want "+
			"SIGHASH_NONE (0x%02x)", rawSig[schnorr.SignatureSize],
			byte(txscript.SigHashNone))
	}

	sig, err := schnorr.ParseSignature(rawSig[:schnorr.SignatureSize])
	if err != nil {
		return fmt.Errorf("parse SIGHASH_NONE schnorr signature: %w",
			err)
	}

	vTx, prevOut, scriptPubKey, err := SingleInputSigHashNoneVirtualTx(
		proofFile,
	)
	if err != nil {
		return err
	}

	prevOutFetcher := txscript.NewCannedPrevOutputFetcher(
		prevOut.PkScript, prevOut.Value,
	)
	sigHashes := txscript.NewTxSigHashes(vTx, prevOutFetcher)
	sigHash, err := txscript.CalcTaprootSignatureHash(
		sigHashes, txscript.SigHashNone, vTx, 0, prevOutFetcher,
	)
	if err != nil {
		return fmt.Errorf("calculate SIGHASH_NONE sighash: %w", err)
	}

	xOnlyKey, err := schnorr.ParsePubKey(
		schnorr.SerializePubKey(scriptPubKey),
	)
	if err != nil {
		return fmt.Errorf("parse asset script key: %w", err)
	}
	if !sig.Verify(sigHash, xOnlyKey) {
		return fmt.Errorf("invalid SIGHASH_NONE asset witness signature")
	}

	return nil
}
