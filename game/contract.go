package game

import (
	"encoding/hex"
	"fmt"
	"math/big"

	crypto "github.com/bsv-blockchain/go-sdk/primitives/hash"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
)

const BetSats = 1000
const BlackjackPayout = BetSats * 3 / 2
const HouseSats = BlackjackPayout
const ContractSats = BetSats + HouseSats

type ContractState struct {
	PlayerIndex   int    `json:"playerIndex"`
	LockingScript string `json:"-"`
	ContractTxid  string `json:"contractTxid"`
	ContractVout  uint32 `json:"-"`
	SettleTxid    string `json:"settleTxid,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	RabinSigHex   string `json:"rabinSig,omitempty"`
	RabinPadHex   string `json:"rabinPadding,omitempty"`
}

func encodeScriptNumber(n *big.Int) []byte {
	if n.Sign() == 0 {
		return nil
	}

	negative := n.Sign() < 0
	absVal := new(big.Int).Abs(n)

	var bytes []byte
	mask := big.NewInt(0xff)
	tmp := new(big.Int).Set(absVal)

	for tmp.Sign() > 0 {
		bytes = append(bytes, byte(new(big.Int).And(tmp, mask).Int64()))
		tmp.Rsh(tmp, 8)
	}

	if bytes[len(bytes)-1]&0x80 != 0 {
		if negative {
			bytes = append(bytes, 0x80)
		} else {
			bytes = append(bytes, 0x00)
		}
	} else if negative {
		bytes[len(bytes)-1] |= 0x80
	}

	return bytes
}

func appendScriptNumber(s *script.Script, n *big.Int) {
	if n.Sign() == 0 {
		_ = s.AppendOpcodes(script.Op0)
		return
	}

	if n.Sign() > 0 && n.BitLen() <= 4 && n.Int64() >= 1 && n.Int64() <= 16 {
		_ = s.AppendOpcodes(byte(0x50 + n.Int64()))
		return
	}

	if n.Sign() < 0 && n.Cmp(big.NewInt(-1)) == 0 {
		_ = s.AppendOpcodes(script.Op1NEGATE)
		return
	}

	bytes := encodeScriptNumber(n)
	_ = s.AppendPushData(bytes)
}

func appendMethodIndex(s *script.Script, idx byte) {
	if idx == 0 {
		_ = s.AppendOpcodes(script.Op0)
	} else {
		_ = s.AppendOpcodes(0x50 + idx)
	}
}

const (
	methodSettleBlackjack = 0
	methodSettleWin       = 1
	methodSettleLoss      = 2
	methodCancel          = 3
)

func DeployPlayerContract(player *Wallet, playerUTXO *UTXO, house *Wallet, houseUTXO *UTXO, oraclePubKey *big.Int, oracleThreshold int64) (*ContractState, *UTXO, *UTXO, error) {
	scriptHex, _, err := compileBlackjackBet(player.PubKeyHex, house.PubKeyHex, oraclePubKey, oracleThreshold, BetSats)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("compile: %w", err)
	}

	txHex, err := buildDualFundingTx(player, house, playerUTXO, houseUTXO, scriptHex, ContractSats)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build funding tx: %w", err)
	}

	txid, err := BroadcastTx(txHex)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("broadcast: %w", err)
	}

	var newPlayerUTXO, newHouseUTXO *UTXO

	playerUTXOs, _ := FindAllUTXOs(txid, player.P2PKH)
	if len(playerUTXOs) > 0 {
		newPlayerUTXO = playerUTXOs[0]
	}

	houseUTXOs, _ := FindAllUTXOs(txid, house.P2PKH)
	if len(houseUTXOs) > 0 {
		newHouseUTXO = houseUTXOs[0]
	}

	cs := &ContractState{
		LockingScript: scriptHex,
		ContractTxid:  txid,
		ContractVout:  0,
	}

	return cs, newPlayerUTXO, newHouseUTXO, nil
}

func SettleBlackjack(cs *ContractState, player *Wallet, outcomeType int64, nonce int64, rabinSig *RabinSignature) (string, error) {
	contractUTXO := &UTXO{
		Txid:     cs.ContractTxid,
		Vout:     cs.ContractVout,
		Satoshis: ContractSats,
		Script:   cs.LockingScript,
	}

	playerScript, _ := script.NewFromHex(player.P2PKH)
	outputs := []*transaction.TransactionOutput{
		{Satoshis: ContractSats, LockingScript: playerScript},
	}

	txHex, err := buildSpendingTxWithUnlockScript(contractUTXO, outputs, func(tx *transaction.Transaction) (*script.Script, error) {
		opPushTxSigBytes, preimage, err := signOpPushTx(tx, 0)
		if err != nil {
			return nil, err
		}

		sigHash := crypto.Sha256d(preimage)
		playerSigBytes, err := signWithHash(player, sigHash)
		if err != nil {
			return nil, err
		}

		s := &script.Script{}
		_ = s.AppendPushData(opPushTxSigBytes)
		appendScriptNumber(s, big.NewInt(outcomeType))
		appendScriptNumber(s, big.NewInt(nonce))
		appendScriptNumber(s, rabinSig.Sig)
		appendScriptNumber(s, rabinSig.Padding)
		_ = s.AppendPushData(playerSigBytes)
		_ = s.AppendPushData(preimage)
		appendMethodIndex(s, methodSettleBlackjack)
		return s, nil
	})
	if err != nil {
		return "", err
	}

	txid, err := BroadcastTx(txHex)
	if err != nil {
		return "", fmt.Errorf("broadcast settle: %w", err)
	}

	cs.SettleTxid = txid
	cs.RabinSigHex = hex.EncodeToString(rabinSig.Sig.Bytes())
	cs.RabinPadHex = hex.EncodeToString(rabinSig.Padding.Bytes())

	return txid, nil
}

func SettleWin(cs *ContractState, player, house *Wallet, outcomeType int64, nonce int64, rabinSig *RabinSignature) (string, error) {
	contractUTXO := &UTXO{
		Txid:     cs.ContractTxid,
		Vout:     cs.ContractVout,
		Satoshis: ContractSats,
		Script:   cs.LockingScript,
	}

	playerScript, _ := script.NewFromHex(player.P2PKH)
	houseScript, _ := script.NewFromHex(house.P2PKH)
	outputs := []*transaction.TransactionOutput{
		{Satoshis: BetSats * 2, LockingScript: playerScript},
		{Satoshis: ContractSats - BetSats*2, LockingScript: houseScript},
	}

	txHex, err := buildSpendingTxWithUnlockScript(contractUTXO, outputs, func(tx *transaction.Transaction) (*script.Script, error) {
		opPushTxSigBytes, preimage, err := signOpPushTx(tx, 0)
		if err != nil {
			return nil, err
		}

		sigHash := crypto.Sha256d(preimage)
		playerSigBytes, err := signWithHash(player, sigHash)
		if err != nil {
			return nil, err
		}

		s := &script.Script{}
		_ = s.AppendPushData(opPushTxSigBytes)
		appendScriptNumber(s, big.NewInt(outcomeType))
		appendScriptNumber(s, big.NewInt(nonce))
		appendScriptNumber(s, rabinSig.Sig)
		appendScriptNumber(s, rabinSig.Padding)
		_ = s.AppendPushData(playerSigBytes)
		_ = s.AppendPushData(preimage)
		appendMethodIndex(s, methodSettleWin)
		return s, nil
	})
	if err != nil {
		return "", err
	}

	txid, err := BroadcastTx(txHex)
	if err != nil {
		return "", fmt.Errorf("broadcast settle: %w", err)
	}

	cs.SettleTxid = txid
	cs.RabinSigHex = hex.EncodeToString(rabinSig.Sig.Bytes())
	cs.RabinPadHex = hex.EncodeToString(rabinSig.Padding.Bytes())

	return txid, nil
}

func SettleLoss(cs *ContractState, house *Wallet, outcomeType int64, nonce int64, rabinSig *RabinSignature) (string, error) {
	contractUTXO := &UTXO{
		Txid:     cs.ContractTxid,
		Vout:     cs.ContractVout,
		Satoshis: ContractSats,
		Script:   cs.LockingScript,
	}

	houseScript, _ := script.NewFromHex(house.P2PKH)
	outputs := []*transaction.TransactionOutput{
		{Satoshis: ContractSats, LockingScript: houseScript},
	}

	txHex, err := buildSpendingTxWithUnlockScript(contractUTXO, outputs, func(tx *transaction.Transaction) (*script.Script, error) {
		opPushTxSigBytes, preimage, err := signOpPushTx(tx, 0)
		if err != nil {
			return nil, err
		}

		sigHash := crypto.Sha256d(preimage)
		houseSigBytes, err := signWithHash(house, sigHash)
		if err != nil {
			return nil, err
		}

		s := &script.Script{}
		_ = s.AppendPushData(opPushTxSigBytes)
		appendScriptNumber(s, big.NewInt(outcomeType))
		appendScriptNumber(s, big.NewInt(nonce))
		appendScriptNumber(s, rabinSig.Sig)
		appendScriptNumber(s, rabinSig.Padding)
		_ = s.AppendPushData(houseSigBytes)
		_ = s.AppendPushData(preimage)
		appendMethodIndex(s, methodSettleLoss)
		return s, nil
	})
	if err != nil {
		return "", err
	}

	txid, err := BroadcastTx(txHex)
	if err != nil {
		return "", fmt.Errorf("broadcast settle: %w", err)
	}

	cs.SettleTxid = txid
	cs.RabinSigHex = hex.EncodeToString(rabinSig.Sig.Bytes())
	cs.RabinPadHex = hex.EncodeToString(rabinSig.Padding.Bytes())

	return txid, nil
}

func SettlePush(cs *ContractState, player, house *Wallet) (string, error) {
	contractUTXO := &UTXO{
		Txid:     cs.ContractTxid,
		Vout:     cs.ContractVout,
		Satoshis: ContractSats,
		Script:   cs.LockingScript,
	}

	txHex, err := buildCancelSpendingTx(player, house, contractUTXO, player.P2PKH, house.P2PKH, BetSats, HouseSats, methodCancel)
	if err != nil {
		return "", err
	}

	txid, err := BroadcastTx(txHex)
	if err != nil {
		return "", fmt.Errorf("broadcast cancel: %w", err)
	}

	cs.SettleTxid = txid
	return txid, nil
}
