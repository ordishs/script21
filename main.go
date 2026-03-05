package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ordishs/script21/game"
)

//go:embed static
var staticFS embed.FS


type PlayerSeat struct {
	Name         string      `json:"name"`
	Hand         []game.Card `json:"hand"`
	HandValue    int         `json:"handValue"`
	Balance      int64       `json:"balance"`
	Outcome      string      `json:"outcome"`
	IsBlackjack  bool        `json:"isBlackjack"`
	IsBust       bool        `json:"isBust"`
	IsStanding   bool        `json:"isStanding"`
	PubKey       string      `json:"pubKey"`
	Address      string      `json:"address"`
	ContractTxid string      `json:"contractTxid,omitempty"`
	SettleTxid   string      `json:"settleTxid,omitempty"`
}

type DealerState struct {
	Hand       []game.Card `json:"hand"`
	HandValue  int         `json:"handValue"`
	ShowHidden bool        `json:"showHidden"`
}

func (d DealerState) VisibleHand() []game.Card {
	if d.ShowHidden || len(d.Hand) == 0 {
		return d.Hand
	}
	return d.Hand[:1]
}

func (d DealerState) VisibleValue() int {
	if d.ShowHidden {
		return d.HandValue
	}
	if len(d.Hand) == 0 {
		return 0
	}
	return game.CardValue(d.Hand[0].Rank)
}

type LogEntry struct {
	Message string `json:"message"`
	Txid    string `json:"txid,omitempty"`
	Type    string `json:"type"`
}

type AuditData struct {
	RoundId        int           `json:"roundId"`
	DeckCommitment string        `json:"deckCommitment"`
	DeckCommitTxid string        `json:"deckCommitTxid"`
	DeckSalt       string        `json:"deckSalt"`
	DeckOrder      []game.Card   `json:"deckOrder"`
	DealerHand     []game.Card   `json:"dealerHand"`
	Players        []AuditPlayer `json:"players"`
	AuditTxid      string        `json:"auditTxid"`
}

type AuditPlayer struct {
	Name         string      `json:"name"`
	Hand         []game.Card `json:"hand"`
	Outcome      string      `json:"outcome"`
	ContractTxid string      `json:"contractTxid"`
	SettleTxid   string      `json:"settleTxid"`
	RabinSig     string      `json:"rabinSig"`
	RabinPadding string      `json:"rabinPadding"`
}

type GameState struct {
	mu sync.Mutex

	Phase        string       `json:"phase"`
	NumPlayers   int          `json:"numPlayers"`
	Round        int          `json:"round"`
	Players      []PlayerSeat `json:"players"`
	Dealer       DealerState  `json:"dealer"`
	ActivePlayer int          `json:"activePlayer"`

	House      *game.Wallet       `json:"-"`
	HouseAddr  string             `json:"houseAddr"`
	HouseBal   int64              `json:"houseBalance"`
	OracleKeys *game.RabinKeyPair `json:"-"`
	OraclePub  string             `json:"oraclePubKey"`

	Deck         []game.Card          `json:"-"`
	DeckCommit   *game.DeckCommitment `json:"-"`
	DeckPosition int                  `json:"-"`
	CommitTxid   string               `json:"deckCommitTxid,omitempty"`

	Contracts     []game.ContractState `json:"-"`
	PlayerWallets []*game.Wallet       `json:"-"`
	PlayerUTXOs   []*game.UTXO         `json:"-"`
	HouseUTXOs    []*game.UTXO         `json:"-"`

	Log       []LogEntry `json:"log"`
	LastAudit *AuditData `json:"-"`
}

var gameState = &GameState{Phase: "welcome"}

func main() {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/new-game", handleNewGame)
	mux.HandleFunc("/api/state", handleState)
	mux.HandleFunc("/api/deal", handleDeal)
	mux.HandleFunc("/api/action", handleAction)
	mux.HandleFunc("/api/dealer", handleDealer)
	mux.HandleFunc("/api/audit", handleAudit)
	mux.HandleFunc("/api/new-round", handleNewRound)
	mux.HandleFunc("/api/tx", handleTx)

	staticSub, _ := fs.Sub(staticFS, "static")
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, _ := staticFS.ReadFile("static/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}

	srv := &http.Server{Addr: ":" + port, Handler: mux}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("Shutting down...")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()

	log.Printf("Script 21 — Blackjack webapp listening on :%s", port)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func jsonResponse(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func jsonError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func stateResponse() map[string]any {
	players := make([]map[string]any, len(gameState.Players))
	for i, p := range gameState.Players {
		players[i] = map[string]any{
			"name":         p.Name,
			"hand":         p.Hand,
			"handValue":    p.HandValue,
			"balance":      p.Balance,
			"outcome":      p.Outcome,
			"isBlackjack":  p.IsBlackjack,
			"isBust":       p.IsBust,
			"isStanding":   p.IsStanding,
			"pubKey":       p.PubKey,
			"address":      p.Address,
			"contractTxid": p.ContractTxid,
			"settleTxid":   p.SettleTxid,
		}
	}

	dealer := map[string]any{
		"hand":       gameState.Dealer.VisibleHand(),
		"handValue":  gameState.Dealer.VisibleValue(),
		"showHidden": gameState.Dealer.ShowHidden,
	}

	return map[string]any{
		"phase":          gameState.Phase,
		"numPlayers":     gameState.NumPlayers,
		"round":          gameState.Round,
		"players":        players,
		"dealer":         dealer,
		"activePlayer":   gameState.ActivePlayer,
		"houseAddr":      gameState.HouseAddr,
		"houseBalance":   gameState.HouseBal,
		"oraclePubKey":   gameState.OraclePub,
		"deckCommitHash": commitHash(),
		"deckCommitTxid": gameState.CommitTxid,
		"log":            gameState.Log,
	}
}

func commitHash() string {
	if gameState.DeckCommit != nil {
		return gameState.DeckCommit.Hash
	}
	return ""
}

func handleNewGame(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonError(w, "POST only", 405)
		return
	}

	var req struct {
		NumPlayers int `json:"numPlayers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "bad request", 400)
		return
	}
	if req.NumPlayers < 1 || req.NumPlayers > 7 {
		jsonError(w, "numPlayers must be 1-7", 400)
		return
	}

	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	gameState.Phase = "setup"
	gameState.NumPlayers = req.NumPlayers
	gameState.Round = 0
	gameState.Log = nil
	gameState.LastAudit = nil

	house, err := game.NewWallet()
	if err != nil {
		jsonError(w, fmt.Sprintf("create house wallet: %v", err), 500)
		return
	}
	gameState.House = house
	gameState.HouseAddr = house.Address

	houseTxid, err := game.FundWallet(house.Address, 0.01)
	if err != nil {
		jsonError(w, fmt.Sprintf("fund house: %v", err), 500)
		return
	}
	gameState.Log = append(gameState.Log, LogEntry{Message: "House funded: 1,000,000 sats", Txid: houseTxid, Type: "fund"})

	gameState.PlayerWallets = make([]*game.Wallet, req.NumPlayers)
	gameState.PlayerUTXOs = make([]*game.UTXO, req.NumPlayers)
	gameState.Players = make([]PlayerSeat, req.NumPlayers)

	for i := 0; i < req.NumPlayers; i++ {
		pw, err := game.NewWallet()
		if err != nil {
			jsonError(w, fmt.Sprintf("create player %d wallet: %v", i+1, err), 500)
			return
		}
		gameState.PlayerWallets[i] = pw

		txid, err := game.FundWallet(pw.Address, 0.001)
		if err != nil {
			jsonError(w, fmt.Sprintf("fund player %d: %v", i+1, err), 500)
			return
		}

		gameState.Players[i] = PlayerSeat{
			Name:    fmt.Sprintf("Player %d", i+1),
			PubKey:  pw.PubKeyHex,
			Address: pw.Address,
		}

		gameState.Log = append(gameState.Log, LogEntry{
			Message: fmt.Sprintf("%s funded: 100,000 sats", gameState.Players[i].Name),
			Txid:    txid,
			Type:    "fund",
		})
	}

	if err := game.Mine(1); err != nil {
		jsonError(w, fmt.Sprintf("mine: %v", err), 500)
		return
	}

	houseUTXO, err := game.FindUTXO(houseTxid, house.P2PKH)
	if err != nil {
		jsonError(w, fmt.Sprintf("find house utxo: %v", err), 500)
		return
	}
	gameState.House.Balance = int64(houseUTXO.Satoshis)
	gameState.HouseBal = gameState.House.Balance
	gameState.HouseUTXOs = []*game.UTXO{houseUTXO}

	for i := 0; i < req.NumPlayers; i++ {
		fundTxid := gameState.Log[i+1].Txid
		utxo, err := game.FindUTXO(fundTxid, gameState.PlayerWallets[i].P2PKH)
		if err != nil {
			jsonError(w, fmt.Sprintf("find player %d utxo: %v", i+1, err), 500)
			return
		}
		gameState.PlayerUTXOs[i] = utxo
		gameState.PlayerWallets[i].Balance = int64(utxo.Satoshis)
		gameState.Players[i].Balance = gameState.PlayerWallets[i].Balance
	}

	oracleKeys, err := game.GenerateRabinKeyPair()
	if err != nil {
		jsonError(w, fmt.Sprintf("generate oracle keys: %v", err), 500)
		return
	}
	gameState.OracleKeys = oracleKeys
	gameState.OraclePub = oracleKeys.N.String()

	gameState.Phase = "ready"
	gameState.Log = append(gameState.Log, LogEntry{Message: "Game initialized. Ready to deal.", Type: "info"})

	jsonResponse(w, stateResponse())
}

func handleState(w http.ResponseWriter, _ *http.Request) {
	gameState.mu.Lock()
	defer gameState.mu.Unlock()
	jsonResponse(w, stateResponse())
}

func handleDeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonError(w, "POST only", 405)
		return
	}

	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	if gameState.Phase != "ready" {
		jsonError(w, "not ready to deal (phase: "+gameState.Phase+")", 400)
		return
	}

	gameState.Round++
	gameState.Deck = game.NewShuffledDeck()
	gameState.DeckPosition = 0

	commit, err := game.CommitDeck(gameState.Deck)
	if err != nil {
		jsonError(w, fmt.Sprintf("commit deck: %v", err), 500)
		return
	}
	gameState.DeckCommit = commit

	if len(gameState.HouseUTXOs) > 0 {
		commitTxHex, err := game.BuildOpReturnTx(gameState.House, gameState.HouseUTXOs[0], []byte(commit.Hash))
		if err != nil {
			jsonError(w, fmt.Sprintf("build commit tx: %v", err), 500)
			return
		}
		commitTxid, err := game.BroadcastTx(commitTxHex)
		if err != nil {
			jsonError(w, fmt.Sprintf("broadcast commit: %v", err), 500)
			return
		}
		gameState.CommitTxid = commitTxid
		gameState.Log = append(gameState.Log, LogEntry{
			Message: fmt.Sprintf("Round %d: Deck committed (SHA-256)", gameState.Round),
			Txid:    commitTxid,
			Type:    "commit",
		})

		changeUTXOs, _ := game.FindAllUTXOs(commitTxid, gameState.House.P2PKH)
		if len(changeUTXOs) > 0 {
			gameState.HouseUTXOs = changeUTXOs
			gameState.House.Balance = int64(changeUTXOs[0].Satoshis)
			gameState.HouseBal = gameState.House.Balance
		}
	}

	gameState.Contracts = make([]game.ContractState, gameState.NumPlayers)
	baseThreshold := int64(gameState.Round * 1000)

	for i := 0; i < gameState.NumPlayers; i++ {
		if gameState.PlayerUTXOs[i] == nil || len(gameState.HouseUTXOs) == 0 {
			jsonError(w, fmt.Sprintf("no UTXO for player %d or house", i+1), 500)
			return
		}

		cs, newPlayerUTXO, newHouseUTXO, err := game.DeployPlayerContract(
			gameState.PlayerWallets[i], gameState.PlayerUTXOs[i],
			gameState.House, gameState.HouseUTXOs[0],
			gameState.OracleKeys.N, baseThreshold+int64(i),
		)
		if err != nil {
			jsonError(w, fmt.Sprintf("deploy contract for player %d: %v", i+1, err), 500)
			return
		}

		cs.PlayerIndex = i
		gameState.Contracts[i] = *cs

		if newPlayerUTXO != nil {
			gameState.PlayerUTXOs[i] = newPlayerUTXO
			gameState.PlayerWallets[i].Balance = int64(newPlayerUTXO.Satoshis)
		} else {
			gameState.PlayerUTXOs[i] = nil
			gameState.PlayerWallets[i].Balance -= game.BetSats
		}
		gameState.Players[i].Balance = gameState.PlayerWallets[i].Balance
		gameState.Players[i].ContractTxid = cs.ContractTxid

		if newHouseUTXO != nil {
			gameState.HouseUTXOs = []*game.UTXO{newHouseUTXO}
			gameState.House.Balance = int64(newHouseUTXO.Satoshis)
		} else {
			if len(gameState.HouseUTXOs) > 1 {
				gameState.HouseUTXOs = gameState.HouseUTXOs[1:]
			} else {
				gameState.HouseUTXOs = nil
			}
			gameState.House.Balance -= game.HouseSats
		}
		gameState.HouseBal = gameState.House.Balance

		gameState.Log = append(gameState.Log, LogEntry{
			Message: fmt.Sprintf("Round %d: %s contract deployed (%d sats: %d player + %d house)", gameState.Round, gameState.Players[i].Name, game.ContractSats, game.BetSats, game.HouseSats),
			Txid:    cs.ContractTxid,
			Type:    "deploy",
		})
	}

	if err := game.Mine(1); err != nil {
		jsonError(w, fmt.Sprintf("mine: %v", err), 500)
		return
	}

	for i := 0; i < gameState.NumPlayers; i++ {
		gameState.Players[i].Hand = []game.Card{gameState.Deck[gameState.DeckPosition], gameState.Deck[gameState.DeckPosition+1]}
		gameState.DeckPosition += 2
		gameState.Players[i].HandValue = game.HandValue(gameState.Players[i].Hand)
		gameState.Players[i].IsBlackjack = game.IsBlackjack(gameState.Players[i].Hand)
		gameState.Players[i].Outcome = ""
		gameState.Players[i].IsBust = false
		gameState.Players[i].IsStanding = false
		gameState.Players[i].SettleTxid = ""
	}

	gameState.Dealer = DealerState{
		Hand:       []game.Card{gameState.Deck[gameState.DeckPosition], gameState.Deck[gameState.DeckPosition+1]},
		HandValue:  game.HandValue([]game.Card{gameState.Deck[gameState.DeckPosition], gameState.Deck[gameState.DeckPosition+1]}),
		ShowHidden: false,
	}
	gameState.DeckPosition += 2

	gameState.ActivePlayer = findNextActivePlayer(-1)
	if gameState.ActivePlayer == -1 {
		gameState.Phase = "dealer-turn"
	} else {
		gameState.Phase = "player-turns"
	}

	gameState.Log = append(gameState.Log, LogEntry{
		Message: fmt.Sprintf("Round %d: Cards dealt to %d player(s)", gameState.Round, gameState.NumPlayers),
		Type:    "deal",
	})

	jsonResponse(w, stateResponse())
}

func findNextActivePlayer(current int) int {
	for i := current + 1; i < gameState.NumPlayers; i++ {
		if !gameState.Players[i].IsBlackjack && !gameState.Players[i].IsBust && !gameState.Players[i].IsStanding {
			return i
		}
	}
	return -1
}

func handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonError(w, "POST only", 405)
		return
	}

	var req struct {
		Player int    `json:"player"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "bad request", 400)
		return
	}

	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	if gameState.Phase != "player-turns" {
		jsonError(w, "not in player-turns phase", 400)
		return
	}

	if req.Player != gameState.ActivePlayer {
		jsonError(w, fmt.Sprintf("not player %d's turn (active: %d)", req.Player, gameState.ActivePlayer), 400)
		return
	}

	p := &gameState.Players[req.Player]

	switch req.Action {
	case "hit":
		if gameState.DeckPosition >= len(gameState.Deck) {
			jsonError(w, "deck exhausted", 500)
			return
		}
		p.Hand = append(p.Hand, gameState.Deck[gameState.DeckPosition])
		gameState.DeckPosition++
		p.HandValue = game.HandValue(p.Hand)
		p.IsBust = game.IsBust(p.Hand)

		if p.IsBust {
			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("%s busts with %d", p.Name, p.HandValue),
				Type:    "action",
			})
		}

	case "stand":
		p.IsStanding = true
		gameState.Log = append(gameState.Log, LogEntry{
			Message: fmt.Sprintf("%s stands with %d", p.Name, p.HandValue),
			Type:    "action",
		})

	default:
		jsonError(w, "action must be 'hit' or 'stand'", 400)
		return
	}

	if p.IsBust || p.IsStanding {
		gameState.ActivePlayer = findNextActivePlayer(gameState.ActivePlayer)
		if gameState.ActivePlayer == -1 {
			gameState.Phase = "dealer-turn"
		}
	}

	jsonResponse(w, stateResponse())
}

func handleDealer(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonError(w, "POST only", 405)
		return
	}

	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	if gameState.Phase != "dealer-turn" {
		jsonError(w, "not dealer's turn (phase: "+gameState.Phase+")", 400)
		return
	}

	allBusted := true
	for _, p := range gameState.Players {
		if !p.IsBust {
			allBusted = false
			break
		}
	}

	if !allBusted {
		for game.DealerShouldHit(gameState.Dealer.Hand) {
			if gameState.DeckPosition >= len(gameState.Deck) {
				break
			}
			gameState.Dealer.Hand = append(gameState.Dealer.Hand, gameState.Deck[gameState.DeckPosition])
			gameState.DeckPosition++
		}
	}

	gameState.Dealer.HandValue = game.HandValue(gameState.Dealer.Hand)
	gameState.Dealer.ShowHidden = true

	dealerBJ := game.IsBlackjack(gameState.Dealer.Hand)

	gameState.Log = append(gameState.Log, LogEntry{
		Message: fmt.Sprintf("Dealer reveals: %d", gameState.Dealer.HandValue),
		Type:    "dealer",
	})

	baseThreshold := int64(gameState.Round * 1000)

	for i := 0; i < gameState.NumPlayers; i++ {
		p := &gameState.Players[i]
		outcome := game.CompareHands(p.HandValue, gameState.Dealer.HandValue, p.IsBlackjack, dealerBJ)
		p.Outcome = outcome

		cs := &gameState.Contracts[i]
		oracleThreshold := baseThreshold + int64(i)

		switch outcome {
		case "blackjack":
			nonce, rabinSig, err := game.RabinSignOutcome(2, oracleThreshold, gameState.OracleKeys)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: oracle signing failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			txid, err := game.SettleBlackjack(cs, gameState.PlayerWallets[i], int64(2), nonce, rabinSig)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: settle failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			p.SettleTxid = txid
			cs.Outcome = outcome
			gameState.PlayerWallets[i].Balance += game.ContractSats
			p.Balance = gameState.PlayerWallets[i].Balance

			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("%s blackjack! +%d sats (3:2)", p.Name, game.ContractSats),
				Txid:    txid,
				Type:    "settle",
			})

		case "win":
			nonce, rabinSig, err := game.RabinSignOutcome(1, oracleThreshold, gameState.OracleKeys)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: oracle signing failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			txid, err := game.SettleWin(cs, gameState.PlayerWallets[i], gameState.House, int64(1), nonce, rabinSig)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: settle failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			p.SettleTxid = txid
			cs.Outcome = outcome
			gameState.PlayerWallets[i].Balance += game.BetSats * 2
			p.Balance = gameState.PlayerWallets[i].Balance
			gameState.House.Balance += int64(game.ContractSats - game.BetSats*2)
			gameState.HouseBal = gameState.House.Balance

			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("%s wins! +%d sats", p.Name, game.BetSats*2),
				Txid:    txid,
				Type:    "settle",
			})

		case "lose":
			nonce, rabinSig, err := game.RabinSignOutcome(0, oracleThreshold, gameState.OracleKeys)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: oracle signing failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			txid, err := game.SettleLoss(cs, gameState.House, int64(0), nonce, rabinSig)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: settle failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			p.SettleTxid = txid
			cs.Outcome = outcome
			gameState.House.Balance += game.ContractSats
			gameState.HouseBal = gameState.House.Balance

			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("%s loses. House takes %d sats", p.Name, game.ContractSats),
				Txid:    txid,
				Type:    "settle",
			})

		case "push":
			txid, err := game.SettlePush(cs, gameState.PlayerWallets[i], gameState.House)
			if err != nil {
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("%s: cancel failed: %v", p.Name, err),
					Type:    "error",
				})
				continue
			}

			p.SettleTxid = txid
			cs.Outcome = outcome
			gameState.PlayerWallets[i].Balance += game.BetSats
			p.Balance = gameState.PlayerWallets[i].Balance
			gameState.House.Balance += game.HouseSats
			gameState.HouseBal = gameState.House.Balance

			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("%s pushes. Bets returned.", p.Name),
				Txid:    txid,
				Type:    "settle",
			})
		}
	}

	if err := game.Mine(1); err != nil {
		gameState.Log = append(gameState.Log, LogEntry{
			Message: fmt.Sprintf("Mine error: %v", err),
			Type:    "error",
		})
	}

	for i := 0; i < gameState.NumPlayers; i++ {
		if gameState.Players[i].SettleTxid != "" {
			utxos, _ := game.FindAllUTXOs(gameState.Players[i].SettleTxid, gameState.PlayerWallets[i].P2PKH)
			if len(utxos) > 0 {
				gameState.PlayerUTXOs[i] = utxos[0]
				gameState.PlayerWallets[i].Balance = int64(utxos[0].Satoshis)
				if gameState.PlayerUTXOs[i] != nil && gameState.Players[i].Outcome == "push" {
					old := gameState.PlayerUTXOs[i]
					gameState.PlayerWallets[i].Balance = int64(old.Satoshis)
				}
				gameState.Players[i].Balance = gameState.PlayerWallets[i].Balance
			}

			houseUtxos, _ := game.FindAllUTXOs(gameState.Players[i].SettleTxid, gameState.House.P2PKH)
			if len(houseUtxos) > 0 {
				gameState.HouseUTXOs = append(gameState.HouseUTXOs, houseUtxos...)
				total := int64(0)
				for _, u := range gameState.HouseUTXOs {
					total += int64(u.Satoshis)
				}
				gameState.House.Balance = total
				gameState.HouseBal = gameState.House.Balance
			}
		}
	}

	gameState.LastAudit = buildAuditData()

	if len(gameState.HouseUTXOs) > 0 {
		auditJSON, _ := json.Marshal(gameState.LastAudit)
		auditTxHex, err := game.BuildOpReturnTx(gameState.House, gameState.HouseUTXOs[0], auditJSON)
		if err == nil {
			auditTxid, err := game.BroadcastTx(auditTxHex)
			if err == nil {
				gameState.LastAudit.AuditTxid = auditTxid
				gameState.Log = append(gameState.Log, LogEntry{
					Message: fmt.Sprintf("Round %d: Audit data published", gameState.Round),
					Txid:    auditTxid,
					Type:    "commit",
				})

				changeUTXOs, _ := game.FindAllUTXOs(auditTxid, gameState.House.P2PKH)
				if len(changeUTXOs) > 0 {
					gameState.HouseUTXOs = changeUTXOs
					gameState.House.Balance = int64(changeUTXOs[0].Satoshis)
					gameState.HouseBal = gameState.House.Balance
				}
			}
		}

		if err := game.Mine(1); err != nil {
			gameState.Log = append(gameState.Log, LogEntry{
				Message: fmt.Sprintf("Mine error: %v", err),
				Type:    "error",
			})
		}
	}

	gameState.Phase = "settlement"

	jsonResponse(w, stateResponse())
}

func buildAuditData() *AuditData {
	audit := &AuditData{
		RoundId:    gameState.Round,
		DealerHand: gameState.Dealer.Hand,
	}

	if gameState.DeckCommit != nil {
		audit.DeckCommitment = gameState.DeckCommit.Hash
		audit.DeckSalt = gameState.DeckCommit.Salt
	}
	audit.DeckCommitTxid = gameState.CommitTxid
	audit.DeckOrder = gameState.Deck

	for i, p := range gameState.Players {
		cs := gameState.Contracts[i]
		audit.Players = append(audit.Players, AuditPlayer{
			Name:         p.Name,
			Hand:         p.Hand,
			Outcome:      p.Outcome,
			ContractTxid: cs.ContractTxid,
			SettleTxid:   cs.SettleTxid,
			RabinSig:     cs.RabinSigHex,
			RabinPadding: cs.RabinPadHex,
		})
	}

	return audit
}

func handleAudit(w http.ResponseWriter, _ *http.Request) {
	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	if gameState.LastAudit == nil {
		jsonError(w, "no audit data available", 404)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=round-%d-audit.json", gameState.LastAudit.RoundId))
	json.NewEncoder(w).Encode(gameState.LastAudit)
}

func handleTx(w http.ResponseWriter, r *http.Request) {
	txid := r.URL.Query().Get("txid")
	if txid == "" {
		jsonError(w, "missing txid query parameter", 400)
		return
	}

	result, err := game.RPCCall("getrawtransaction", txid, true)
	if err != nil {
		jsonError(w, fmt.Sprintf("getrawtransaction: %v", err), 500)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write(result)
}

func handleNewRound(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonError(w, "POST only", 405)
		return
	}

	gameState.mu.Lock()
	defer gameState.mu.Unlock()

	if gameState.Phase != "settlement" {
		jsonError(w, "round not complete (phase: "+gameState.Phase+")", 400)
		return
	}

	if err := game.Mine(1); err != nil {
		jsonError(w, fmt.Sprintf("mine: %v", err), 500)
		return
	}

	for i := range gameState.Players {
		gameState.Players[i].Hand = nil
		gameState.Players[i].HandValue = 0
		gameState.Players[i].Outcome = ""
		gameState.Players[i].IsBlackjack = false
		gameState.Players[i].IsBust = false
		gameState.Players[i].IsStanding = false
		gameState.Players[i].ContractTxid = ""
		gameState.Players[i].SettleTxid = ""
	}

	gameState.Dealer = DealerState{}
	gameState.ActivePlayer = 0
	gameState.Contracts = nil
	gameState.DeckCommit = nil
	gameState.CommitTxid = ""
	gameState.Phase = "ready"

	gameState.Log = append(gameState.Log, LogEntry{
		Message: "New round ready.",
		Type:    "info",
	})

	jsonResponse(w, stateResponse())
}
