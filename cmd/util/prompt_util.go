package util

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"

	jarviscommon "github.com/tranvictor/jarvis/common"
	jarvisnetworks "github.com/tranvictor/jarvis/networks"
	"github.com/tranvictor/jarvis/txanalyzer/erc7730"
	"github.com/tranvictor/jarvis/ui"
	"github.com/tranvictor/jarvis/util"
	"github.com/tranvictor/jarvis/vet"
)

const (
	NEXT                     int    = -1
	BACK                     int    = -2
	CUSTOM                   int    = -3
	CONSTRUCTOR_METHOD_INDEX uint64 = 1000000 // assuming there is no contract with more than 1m methods
)

type StringValidator func(st string) error

// PromptInputWithValidation shows a label, then loops until the validator passes.
func PromptInputWithValidation(u ui.UI, label string, validator StringValidator) string {
	if label != "" {
		u.Info(label)
	}
	return u.Ask(func(s string) error {
		return validator(s)
	})
}

// PromptIndex shows a label and loops until the user enters a valid index in
// [min, max] or one of the navigation keywords "next", "back", "custom".
func PromptIndex(u ui.UI, label string, min, max int) int {
	if label != "" {
		u.Info(label)
	}
	for {
		input := strings.TrimSpace(u.Ask(nil))
		switch input {
		case "next":
			return NEXT
		case "back":
			return BACK
		case "custom":
			return CUSTOM
		}
		index, err := strconv.Atoi(input)
		if err != nil {
			u.Error("please enter a number between %d and %d, or 'next' / 'back' / 'custom'", min, max)
			continue
		}
		if min <= index && index <= max {
			return index
		}
		u.Error("please enter a number between %d and %d", min, max)
	}
}

// PromptInput shows an optional label and reads one line.
func PromptInput(u ui.UI, label string) string {
	if label != "" {
		u.Info(label)
	}
	return u.Ask(nil)
}

// convertParamInput turns one line of user input into the typed value the ABI
// encoder expects for input. Arrays and tuples are entered as a single
// bracketed line ("[a, b]", "(a, b)") and delegated to ConvertParamStrToArray,
// which uses abi.Type.GetType() via reflect to build the exact slice type.
func convertParamInput(input abi.Argument, raw string, network jarvisnetworks.Network) (any, error) {
	inpStr := strings.TrimSpace(raw)
	switch input.Type.T {
	case abi.SliceTy, abi.ArrayTy:
		return util.ConvertParamStrToArray(input.Name, input.Type, inpStr, network)
	default:
		return util.ConvertParamStrToType(input.Name, input.Type, inpStr, network)
	}
}

// foldableInputLen is the longest typed answer we fold into the "→" line on a
// TTY. RewriteLastLine can only clear one physical row, so an answer that may
// have wrapped is left in place rather than risk leaving fragments behind.
const foldableInputLen = 60

// echoParam shows what jarvis understood from the user's answer. The first
// line replaces the raw "> answer" row on a TTY (when it is short enough to be
// sure it occupied one row); nested values follow as an indented tree.
func echoParam(u ui.UI, analyzer util.TxAnalyzer, contract string, input abi.Argument, value any, raw string, fold bool) {
	// Only integers can be token amounts; skip the ERC-20 lookup otherwise.
	if t := input.Type.T; t != abi.UintTy && t != abi.IntTy {
		contract = ""
	}
	d := util.NewParamDisplay(analyzer.ParamAsJarvisParamResultFor(contract, input.Name, input.Type, value))
	lines := util.ParamValueLines(u, d)
	if len(lines) == 0 {
		return
	}
	first := "  → " + lines[0]
	if fold && len(raw) <= foldableInputLen {
		u.RewriteLastLine(first)
	} else {
		u.Info("%s", first)
	}
	for _, l := range lines[1:] {
		u.Info("    %s", l)
	}
}

// nextSigningNote carries context from a caller that knows what the next EOA
// transaction is for (e.g. runSafeExecute) into PromptTxConfirmation, which
// only sees the raw transaction. It is consumed by the next confirmation.
var nextSigningNote *SigningNote

// SigningNote annotates the next EOA signing card.
type SigningNote struct {
	// ExecutesSafeTxHash marks the tx as the execTransaction of a Safe tx the
	// user has just reviewed, so the card links to it and collapses the call.
	ExecutesSafeTxHash string
	// CollapseCallNote, when set, collapses the next EOA card's call with this
	// muted suffix (the inner Classic/Safe tx was just shown).
	CollapseCallNote string
	// WalletName and WalletKind describe the signing account; the name fills
	// in for an address-book entry when there is none, the kind is shown
	// next to the signer.
	WalletName string
	WalletKind string
	// SignerBalance, when known, enables the insufficient-funds warning.
	SignerBalance *big.Int
}

// SetNextSigningNote attaches a note to the next PromptTxConfirmation call.
func SetNextSigningNote(n SigningNote) { nextSigningNote = &n }

// mergeSigningNote fills the empty fields of the pending note from n, so a
// caller that only knows the wallet does not erase a caller that only knows
// the Safe context (or vice versa).
func mergeSigningNote(n SigningNote) {
	if nextSigningNote == nil {
		nextSigningNote = &SigningNote{}
	}
	if nextSigningNote.ExecutesSafeTxHash == "" {
		nextSigningNote.ExecutesSafeTxHash = n.ExecutesSafeTxHash
	}
	if nextSigningNote.CollapseCallNote == "" {
		nextSigningNote.CollapseCallNote = n.CollapseCallNote
	}
	if nextSigningNote.WalletName == "" {
		nextSigningNote.WalletName = n.WalletName
	}
	if nextSigningNote.WalletKind == "" {
		nextSigningNote.WalletKind = n.WalletKind
	}
	if nextSigningNote.SignerBalance == nil {
		nextSigningNote.SignerBalance = n.SignerBalance
	}
}

// ErrUserCancelled is returned when the operator declines the signing card.
// Nothing has been signed or sent at that point; callers should exit quietly.
var ErrUserCancelled = errors.New("cancelled by user")

// WarnCancelled is the one-line message for a declined confirm. Callers that
// prompt outside PromptTxConfirmation should use this so every cancel reads
// the same.
func WarnCancelled(u ui.UI) {
	u.Warn("Cancelled — nothing was signed or sent.")
}

// PromptTxConfirmation displays the signing card for tx and asks the user to
// confirm before signing. Returns an error if the user aborts.
func PromptTxConfirmation(
	u ui.UI,
	analyzer util.TxAnalyzer,
	from jarviscommon.Address,
	tx *types.Transaction,
	customABIs map[string]*abi.ABI,
	network jarvisnetworks.Network,
) error {
	note := nextSigningNote
	nextSigningNote = nil
	card, err := buildEOASigningCard(u, analyzer, from, tx, customABIs, network, note)
	if err != nil {
		PrintKnownSigningInfo(u, card)
		u.Error("%s", err)
		return err
	}
	if !ConfirmSigningCard(u, card) {
		WarnCancelled(u)
		return ErrUserCancelled
	}
	return nil
}

// buildEOASigningCard assembles the SigningCard for a raw EOA transaction:
// resolves the destination, decodes the calldata when it targets a contract,
// and derives the warnings.
func buildEOASigningCard(
	u ui.UI,
	analyzer util.TxAnalyzer,
	from jarviscommon.Address,
	tx *types.Transaction,
	customABIs map[string]*abi.ABI,
	network jarvisnetworks.Network,
	note *SigningNote,
) (*SigningCard, error) {
	symbol := network.GetNativeTokenSymbol()
	// The card shows checksummed hex whatever form the wallet file stored.
	from.Address = jarviscommon.HexToAddress(from.Address).Hex()
	if note != nil && note.WalletName != "" && !jarviscommon.IsKnownAddress(from) {
		from.Desc = note.WalletName
	}
	legacy := tx.Type() == types.LegacyTxType
	price := tx.GasFeeCap()
	if legacy {
		price = tx.GasPrice()
	}
	card := &SigningCard{
		Kind:    "EOA transaction",
		Network: network.GetName(),
		Signer:  util.StyledAddress(from),
		Nonce:   fmt.Sprintf("%d", tx.Nonce()),
		Gas:     FormatGasLine(legacy, tx.GasPrice(), tx.GasFeeCap(), tx.GasTipCap(), tx.Gas(), symbol),
	}
	if note != nil {
		card.Wallet = note.WalletKind
	}
	if tx.Value().Sign() > 0 {
		card.Value = jarviscommon.BigToFloatString(tx.Value(), network.GetNativeTokenDecimal()) + " " + symbol
	}
	maxCost := new(big.Int).Add(tx.Value(), MaxGasCost(price, tx.Gas()))
	var balance *big.Int
	if note != nil {
		balance = note.SignerBalance
	}

	if tx.To() == nil {
		card.CreateAddress = crypto.CreateAddress(jarviscommon.HexToAddress(from.Address), tx.Nonce()).Hex()
		if len(tx.Data()) > 0 {
			card.RawData = "0x" + ethcommon.Bytes2Hex(tx.Data())
		}
		warn := WarningInput{
			Value: tx.Value(), NativeSymbol: symbol, NativeDecimals: network.GetNativeTokenDecimal(),
			SignerBalance: balance, MaxCost: maxCost,
		}
		card.Warnings = SigningWarnings(warn)
		warn.HasData = len(tx.Data()) > 0
		attachVetCreate(card, warn, network, tx.Data())
		card.Prompt = fmt.Sprintf("Sign and broadcast contract creation (%s)?", gasCostOnly(card.Gas))
		return card, nil
	}

	toHex := tx.To().Hex()
	isERC20, _ := util.IsERC20(toHex, network)
	if isERC20 {
		// Warm the caches so the analyzer below annotates token amounts.
		util.GetERC20Symbol(toHex, network)
		util.GetERC20Decimal(toHex, network)
	}
	to := util.GetJarvisAddress(toHex, network)
	card.To = util.StyledAddress(to)

	isContract, err := util.IsContract(toHex, network)
	if err != nil {
		return card, err
	}
	warn := WarningInput{
		To: to, ToIsContract: isContract, ToIsERC20: isERC20, Value: tx.Value(), NativeSymbol: symbol,
		NativeDecimals: network.GetNativeTokenDecimal(),
		HasData:        len(tx.Data()) > 0, SignerBalance: balance, MaxCost: maxCost,
	}
	fill7702(card, &warn, toHex, tx, network)

	var fc *jarviscommon.FunctionCall
	if len(tx.Data()) > 0 {
		// Decode even when eth_getCode didn't flag a contract: Classic msig
		// approve is confirmTransaction to the wallet, and a failed code
		// lookup used to dump the raw 36 bytes instead of the built-in ABI.
		fc = analyzer.AnalyzeFunctionCallRecursively(util.GetABI, tx.Value(), toHex, tx.Data(), customABIs)
		warn.Call = fc
		if fc != nil && (fc.Method != "" || isContract || warn.Delegation != "") {
			card.Call = util.NewFunctionCallDisplay(fc, network)
			if fc.Method != "" {
				card.ClearSign = func(cu ui.UI) { renderContractClearSign(cu, tx, fc, network, customABIs) }
			}
		} else {
			card.RawData = "0x" + ethcommon.Bytes2Hex(tx.Data())
		}
	} else if tx.Value().Sign() > 0 {
		card.Call = util.NewFunctionCallDisplay(&jarviscommon.FunctionCall{
			Destination: to, Value: tx.Value(),
		}, network)
	}

	if note != nil && note.ExecutesSafeTxHash != "" {
		card.Kind = "Safe execution"
		card.CollapseCall = card.Call != nil && card.Call.Method == "execTransaction"
		card.Safe = &SafeCardFields{Executes: note.ExecutesSafeTxHash}
		// Safe params were already shown on the Safe card; only the EOA facts
		// remain on this one.
		card.Safe.Operation, card.Safe.SafeNonce, card.Safe.SafeTxHash = "", "", ""
	}
	if note != nil && note.CollapseCallNote != "" {
		card.CollapseCall = true
		card.CollapseNote = note.CollapseCallNote
	}

	card.Warnings = SigningWarnings(warn)
	attachVet(card, warn, network)
	card.Prompt = fmt.Sprintf("Sign and broadcast (%s)?", gasCostOnly(card.Gas))
	return card, nil
}

// gasCostOnly extracts the "≈ 0.0017 ETH" head of a FormatGasLine string.
func gasCostOnly(gas string) string {
	if i := strings.Index(gas, "   ("); i >= 0 {
		return gas[:i]
	}
	return gas
}

func fill7702(card *SigningCard, warn *WarningInput, toHex string, tx *types.Transaction, network jarvisnetworks.Network) {
	if d, ok, err := util.DelegationOf(toHex, network); err == nil && ok {
		da := util.GetJarvisAddress(d.Hex(), network)
		card.Delegation = util.StyledAddress(da)
		warn.Delegation = d.Hex()
	}
	auths := vet.AuthorizationsFromTx(tx)
	if len(auths) == 0 {
		return
	}
	warn.Authorizations = auths
	card.Authorizations = authCardRows(auths, network)
}

func authCardRows(auths []vet.Authorization, network jarvisnetworks.Network) []AuthCardRow {
	out := make([]AuthCardRow, 0, len(auths))
	for _, a := range auths {
		row := AuthCardRow{
			Nonce:   fmt.Sprintf("%d", a.Nonce),
			ChainID: fmt.Sprintf("%d", a.ChainID),
		}
		if a.Authority != "" {
			row.Authority = util.StyledAddress(util.GetJarvisAddress(a.Authority, network))
		} else {
			row.Authority = ui.StyledText{Text: "unknown signer", Severity: ui.SeverityWarn}
		}
		if a.Address == "" || ethcommon.HexToAddress(a.Address) == (ethcommon.Address{}) {
			row.Revoke = true
			row.Target = ui.StyledText{Text: "revoke"}
		} else {
			row.Target = util.StyledAddress(util.GetJarvisAddress(a.Address, network))
		}
		out = append(out, row)
	}
	return out
}

// PromptTxData guides the user through selecting a method and filling its
// parameters, then returns the ABI-encoded call data.
func PromptTxData(
	u ui.UI,
	analyzer util.TxAnalyzer,
	contractAddress string,
	methodIndex uint64,
	prefills []string,
	prefillMode bool,
	a *abi.ABI,
	customABIs map[string]*abi.ABI,
	network jarvisnetworks.Network,
) ([]byte, error) {
	method, params, err := PromptFunctionCallData(
		u,
		analyzer,
		contractAddress,
		methodIndex,
		prefills,
		prefillMode,
		"write",
		a,
		customABIs,
		network,
	)
	if err != nil {
		return []byte{}, err
	}

	for _, param := range params {
		jarviscommon.DebugPrintf("param: %+v\n", param)
	}

	if method.Type == abi.Constructor {
		return method.Inputs.Pack(params...)
	}

	return a.Pack(method.Name, params...)
}

type orderedMethods []abi.Method

func (m orderedMethods) Len() int           { return len(m) }
func (m orderedMethods) Swap(i, j int)      { m[i], m[j] = m[j], m[i] }
func (m orderedMethods) Less(i, j int) bool { return m[i].Name < m[j].Name }

// AllZeroParamFunctions returns all read-only ABI methods that take no inputs.
func AllZeroParamFunctions(a *abi.ABI) []abi.Method {
	methods := []abi.Method{}
	for _, m := range a.Methods {
		if m.IsConstant() && len(m.Inputs) == 0 {
			methods = append(methods, m)
		}
	}
	sort.Sort(orderedMethods(methods))
	return methods
}

// PromptMethod lists the available methods and lets the user choose one.
// If methodIndex is non-zero, that method is selected without prompting.
func PromptMethod(u ui.UI, a *abi.ABI, methodIndex uint64, mode string) (*abi.Method, string, error) {
	methods := []abi.Method{}
	if mode == "write" {
		for _, m := range a.Methods {
			if !m.IsConstant() {
				methods = append(methods, m)
			}
		}
	} else {
		for _, m := range a.Methods {
			if m.IsConstant() {
				methods = append(methods, m)
			}
		}
	}
	sort.Sort(orderedMethods(methods))
	if len(methods) == 0 {
		return nil, "", fmt.Errorf("the contract has no %s methods", mode)
	}
	if methodIndex == 0 {
		u.Info("%s functions:", mode)
		for i, m := range methods {
			u.Info("%d. %s", i+1, m.Name)
		}
		methodIndex = uint64(
			PromptIndex(
				u,
				fmt.Sprintf("Please choose method index [%d, %d]", 1, len(methods)),
				1,
				len(methods),
			),
		)
		method := &methods[methodIndex-1]
		return method, method.Name, nil
	} else if methodIndex == CONSTRUCTOR_METHOD_INDEX {
		method := a.Constructor
		return &method, "constructor", nil
	} else if int(methodIndex) > len(methods) {
		return nil, "", fmt.Errorf("the contract doesn't have %d(th) %s method", methodIndex, mode)
	} else {
		method := &methods[methodIndex-1]
		return method, method.Name, nil
	}
}

// PromptFunctionCallData guides the user through picking a method and filling
// all its parameters interactively or from prefills.
func PromptFunctionCallData(
	u ui.UI,
	analyzer util.TxAnalyzer,
	contractAddress string,
	methodIndex uint64,
	prefills []string,
	prefillMode bool,
	mode string,
	a *abi.ABI,
	customABIs map[string]*abi.ABI,
	network jarvisnetworks.Network,
) (method *abi.Method, params []any, err error) {
	method, methodName, err := PromptMethod(u, a, methodIndex, mode)
	if err != nil {
		return nil, nil, err
	}

	contract := util.StyledAddress(util.GetJarvisAddress(contractAddress, network))
	if method.Type == abi.Constructor {
		u.Info("%s  →  new contract at %s", u.Style(ui.StyledText{Text: methodName, Severity: ui.SeverityCritical}), contractAddress)
	} else {
		u.Info("%s  →  %s", u.Style(ui.StyledText{Text: methodName, Severity: ui.SeverityCritical}), u.Style(contract))
	}

	inputs := method.Inputs
	if prefillMode && len(inputs) != len(prefills) {
		return nil, nil, fmt.Errorf("you must specify enough params in prefilled mode")
	}

	paramUI := u.Indent()
	params = []any{}
	for pi := 0; pi < len(inputs); {
		input := inputs[pi]
		paramUI.Info("%d. %s  %s", pi+1, input.Name,
			paramUI.Style(ui.StyledText{Text: input.Type.String(), Severity: ui.SeverityMuted}))

		interactive := !prefillMode || prefills[pi] == "?"
		raw := ""
		if interactive {
			raw = paramUI.Ask(nil)
		} else {
			raw = prefills[pi]
		}

		inputParam, err := convertParamInput(input, raw, network)
		if err != nil {
			paramUI.Error("✗ %s", err)
			if hint := inputHint(input.Type, network); hint != "" && interactive {
				paramUI.Info("%s", paramUI.Style(ui.StyledText{Text: hint, Severity: ui.SeverityMuted}))
			}
			if !interactive {
				return nil, nil, fmt.Errorf("your input is not valid: %w", err)
			}
			continue
		}

		echoParam(paramUI, analyzer, contractAddress, input, inputParam, raw, interactive)
		params = append(params, inputParam)
		pi++
	}
	return method, params, nil
}

// inputHint is the one-line reminder of the accepted input forms for a type,
// shown after a rejected answer so the operator doesn't have to guess.
func inputHint(t abi.Type, network jarvisnetworks.Network) string {
	switch t.T {
	case abi.UintTy, abi.IntTy:
		return fmt.Sprintf("accepted: raw integer (1000000), hex (0xf4240), or amount with token (0.5 %s, 1000 USDC)",
			network.GetNativeTokenSymbol())
	case abi.AddressTy:
		return "accepted: 0x address or an address-book name (jarvis addr to list)"
	case abi.BoolTy:
		return "accepted: true / false"
	case abi.BytesTy, abi.FixedBytesTy:
		return "accepted: 0x-prefixed hex"
	case abi.SliceTy, abi.ArrayTy:
		return "accepted: comma-separated items in brackets, e.g. [a, b, c]"
	}
	return ""
}

// renderContractClearSign asks the shared ERC-7730 engine for a
// ClearSignedView of this transaction and, when one is available,
// emits it inside a green-bordered box. The engine is lazy-loaded
// process-wide so first invocation pays a one-time directory walk
// (and a registry sync on the very first run with no local cache).
func renderContractClearSign(
	u ui.UI,
	tx *types.Transaction,
	fc *jarviscommon.FunctionCall,
	network jarvisnetworks.Network,
	customABIs map[string]*abi.ABI,
) {
	if tx == nil || tx.To() == nil || fc == nil {
		return
	}
	RenderContractClearSign(u, network, tx.To().Hex(), tx.Value(), tx.Data(), fc.Params, customABIs)
}

// RenderContractClearSign asks the shared ERC-7730 engine for a
// ClearSignedView of this call and, when one is available, emits it
// inside a green-bordered box. Returns false when no descriptor
// applies or the engine errors — callers treat that as "print
// nothing extra".
func RenderContractClearSign(
	u ui.UI,
	network jarvisnetworks.Network,
	to string,
	value *big.Int,
	data []byte,
	params []jarviscommon.ParamResult,
	customABIs map[string]*abi.ABI,
) bool {
	return renderMatchedContract(u, network, to, value, data, params, customABIs, erc7730.Render, true)
}

func renderMatchedContract(
	u ui.UI,
	network jarvisnetworks.Network,
	to string,
	value *big.Int,
	data []byte,
	params []jarviscommon.ParamResult,
	customABIs map[string]*abi.ABI,
	paint func(ui.UI, *erc7730.ClearSignedView),
	autoSync bool,
) bool {
	if to == "" || len(data) < 4 {
		return false
	}
	var contractABI *abi.ABI
	if customABIs != nil {
		contractABI = customABIs[strings.ToLower(to)]
	}
	if contractABI == nil {
		if a, err := util.GetABI(to, network); err == nil {
			contractABI = a
		}
	}
	engine := erc7730.DefaultEngine()
	if !autoSync {
		engine.AutoSyncEvery = 0
	}
	view, err := engine.ContractView(
		context.Background(),
		network.GetChainID(),
		to,
		value,
		data,
		params,
		contractABI,
	)
	if err != nil || view == nil {
		return false
	}
	paint(u, view)
	return true
}

// InfoClearSign returns an AnalyzeAndPrint hook that attaches the
// ERC-7730 panel to a TxDisplay. printTxDisplay invokes it above the
// ABI call on info layouts; PostSign skips it because the signing
// card already showed the same panel.
func InfoClearSign(network jarvisnetworks.Network) func(*util.TxDisplay, *jarviscommon.TxResult, map[string]*abi.ABI) {
	return func(d *util.TxDisplay, result *jarviscommon.TxResult, abis map[string]*abi.ABI) {
		if d == nil || result == nil || result.FunctionCall == nil {
			return
		}
		fc := result.FunctionCall
		d.ClearSign = func(u ui.UI) {
			renderInfoClearSign(u, network, fc, abis)
		}
	}
}

// renderInfoClearSign walks the analysed call tree and prints an
// ERC-7730 panel for every matching call (top-level, then inner
// MultiSend / Safe execTransaction destinations). Fail-closed: no
// match prints nothing.
func renderInfoClearSign(
	u ui.UI,
	network jarvisnetworks.Network,
	fc *jarviscommon.FunctionCall,
	customABIs map[string]*abi.ABI,
) {
	forEachFunctionCall(fc, func(call *jarviscommon.FunctionCall) {
		if call.Method == "" {
			return
		}
		renderMatchedContract(u, network, call.Destination.Address, call.Value, call.Data, call.Params, customABIs, erc7730.RenderInfo, false)
	})
}

func forEachFunctionCall(fc *jarviscommon.FunctionCall, fn func(*jarviscommon.FunctionCall)) {
	if fc == nil {
		return
	}
	fn(fc)
	for _, inner := range fc.DecodedFunctionCalls {
		forEachFunctionCall(inner, fn)
	}
}
