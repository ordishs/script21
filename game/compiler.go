//go:generate go run ../cmd/runarc ../BlackjackBet.runar.ts > blackjackbet_anf.json

package game

import (
	_ "embed"
	"fmt"
	"math/big"

	"github.com/icellan/runar/compilers/go/codegen"
	"github.com/icellan/runar/compilers/go/ir"
)

//go:embed blackjackbet_anf.json
var anfJSON []byte

func compileBlackjackBet(playerPubKeyHex, housePubKeyHex string, oraclePubKey *big.Int, oracleThreshold int64, betAmount int64) (scriptHex string, scriptAsm string, err error) {
	program, err := ir.LoadIRFromBytes(anfJSON)
	if err != nil {
		return "", "", fmt.Errorf("load IR: %w", err)
	}

	for i := range program.Properties {
		switch program.Properties[i].Name {
		case "playerPubKey":
			program.Properties[i].InitialValue = playerPubKeyHex
		case "housePubKey":
			program.Properties[i].InitialValue = housePubKeyHex
		case "oraclePubKey":
			program.Properties[i].InitialValue = new(big.Int).Set(oraclePubKey)
		case "oracleThreshold":
			program.Properties[i].InitialValue = float64(oracleThreshold)
		case "betAmount":
			program.Properties[i].InitialValue = float64(betAmount)
		case "p2pkhPrefix":
			program.Properties[i].InitialValue = "1976a914"
		case "p2pkhSuffix":
			program.Properties[i].InitialValue = "88ac"
		}
	}

	stackMethods, err := codegen.LowerToStack(program)
	if err != nil {
		return "", "", fmt.Errorf("stack lower: %w", err)
	}

	emitResult, err := codegen.Emit(stackMethods)
	if err != nil {
		return "", "", fmt.Errorf("emit: %w", err)
	}

	return emitResult.ScriptHex, emitResult.ScriptAsm, nil
}
