package blnk

import (
	"errors"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

func bigFrom(t *testing.T, s string) *big.Int {
	t.Helper()
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatal("bad big int")
	}
	return v
}

func validTx() RecordTransactionRequest {
	return RecordTransactionRequest{
		PreciseAmount: big.NewInt(2_500_000), Precision: 1_000_000,
		Reference: "ref-1", Currency: "USDC", Description: "deposit",
		Source: "@onchain", Destination: "bln_user1",
	}
}

// --- ledgers ------------------------------------------------------------------

func TestLedgers(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r recorded) {
		switch {
		case r.Method == "POST" && r.Path == "/ledgers":
			jsonReply(201, map[string]any{"ledger_id": "ldg_1", "name": "Customer Wallets", "created_at": "2026-11-24T10:00:00Z", "meta_data": map[string]any{"a": "b"}})(w, r)
		case r.Method == "GET" && r.Path == "/ledgers/ldg_1":
			jsonReply(200, map[string]any{"ledger_id": "ldg_1", "name": "Customer Wallets", "created_at": "2026-11-24T10:00:00Z"})(w, r)
		case r.Method == "GET" && r.Path == "/ledgers":
			jsonReply(200, []any{map[string]any{"ledger_id": "ldg_1", "name": "A"}, map[string]any{"ledger_id": "ldg_2", "name": "B"}})(w, r)
		default:
			w.WriteHeader(404)
		}
	})
	c := client(t, s)

	l, err := c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "Customer Wallets", MetaData: map[string]any{"a": "b"}})
	if err != nil || l.LedgerID != "ldg_1" || l.CreatedAt.Year() != 2026 || l.MetaData["a"] != "b" {
		t.Fatalf("Create = %+v, %v", l, err)
	}
	body := s.last().json(t)
	if body["name"] != "Customer Wallets" || len(body) != 2 {
		t.Errorf("request body = %v", body)
	}

	if got, err := c.Ledgers.Get(ctx(t), "ldg_1"); err != nil || got.Name != "Customer Wallets" {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if list, err := c.Ledgers.List(ctx(t)); err != nil || len(list) != 2 {
		t.Errorf("List = %v, %v", list, err)
	}
	if _, err := c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "  "}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("blank name err = %v", err)
	}
	if _, err := c.Ledgers.Get(ctx(t), "ldg_missing"); !IsNotFound(err) {
		t.Errorf("err = %v", err)
	}
}

// --- balances -----------------------------------------------------------------

func TestBalances_CreateGetAndHugeAmounts(t *testing.T) {
	huge := "123456789012345678901234567890" // far beyond int64 and float64 precision
	s := newServer(t, func(w http.ResponseWriter, r recorded) {
		balance := `{"balance_id":"bln_1","ledger_id":"ldg_1","identity_id":"idt_1","currency":"USDC","indicator":"@treasury",
			"balance":` + huge + `,"inflight_balance":0,"credit_balance":` + huge + `,"inflight_credit_balance":0,
			"debit_balance":0,"inflight_debit_balance":0,"queued_credit_balance":5,"queued_debit_balance":0,
			"created_at":"2026-11-24T10:00:00Z","inflight_expires_at":"0001-01-01T00:00:00Z","meta_data":{"k":"v"}}`
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(balance))
	})
	c := client(t, s)

	b, err := c.Balances.Create(ctx(t), CreateBalanceRequest{LedgerID: "ldg_1", Currency: "USDC", IdentityID: "idt_1", Indicator: "@treasury", MetaData: map[string]any{"k": "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Balance.String() != huge || b.CreditBalance.String() != huge {
		t.Errorf("balance = %s; amounts must not lose precision", b.Balance)
	}
	if b.QueuedCreditBalance.Int64() != 5 || b.Indicator != "@treasury" || !b.InflightExpiresAt.IsZero() {
		t.Errorf("balance = %+v", b)
	}
	req := s.last().json(t)
	if req["ledger_id"] != "ldg_1" || req["currency"] != "USDC" || req["indicator"] != "@treasury" {
		t.Errorf("request = %v", req)
	}

	if _, err := c.Balances.Get(ctx(t), "bln_1", false); err != nil {
		t.Fatal(err)
	}
	if r := s.last(); r.Path != "/balances/bln_1" || r.Query != "" {
		t.Errorf("Get(false) hit %s?%s", r.Path, r.Query)
	}
	if _, err := c.Balances.Get(ctx(t), "bln_1", true); err != nil {
		t.Fatal(err)
	}
	if r := s.last(); r.Query != "with_queued=true" {
		t.Errorf("Get(true) query = %q", r.Query)
	}
	if _, err := c.Balances.GetByIndicator(ctx(t), "@treasury", "USDC"); err != nil {
		t.Fatal(err)
	}
	if got := s.last().Path; got != "/balances/indicator/@treasury/currency/USDC" {
		t.Errorf("indicator path = %q", got)
	}
}

func TestBalances_Validation(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{}))
	c := client(t, s)
	for name, req := range map[string]CreateBalanceRequest{
		"no ledger":     {Currency: "USD"},
		"no currency":   {LedgerID: "ldg_1"},
		"bad indicator": {LedgerID: "ldg_1", Currency: "USD", Indicator: "treasury"},
	} {
		if _, err := c.Balances.Create(ctx(t), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if s.count() != 0 {
		t.Error("invalid requests must not be sent")
	}
}

// --- transactions -------------------------------------------------------------

func TestRecord_SendsExactIntegerAmountsAndFormatsTimes(t *testing.T) {
	s := newServer(t, jsonReply(201, map[string]any{
		"transaction_id": "txn_1", "status": "QUEUED", "reference": "ref-1", "currency": "USDC",
		"precise_amount": 123456789012345678, "precision": 1000000, "amount_string": "123456789012.345678",
		"source": "@onchain", "destination": "bln_user1", "hash": "h", "created_at": "2026-11-24T10:00:00Z",
		"scheduled_for": "2026-11-24T10:00:00Z", "inflight_expiry_date": "0001-01-01T00:00:00Z",
	}))
	c := client(t, s)

	req := validTx()
	req.PreciseAmount = bigFrom(t, "99999999999999999999") // > int64 max
	req.InflightExpiryDate = NewTime(time.Date(2027, 1, 2, 3, 4, 5, 678_000_000, time.UTC))
	req.MetaData = map[string]any{"chain": "base", "tx": "0xabc"}
	req.Inflight = true

	tx, err := c.Transactions.Record(ctx(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if tx.TransactionID != "txn_1" || tx.Status != StatusQueued || tx.PreciseAmount.String() != "123456789012345678" || tx.AmountString != "123456789012.345678" {
		t.Errorf("tx = %+v", tx)
	}

	r := s.last()
	if r.Method != "POST" || r.Path != "/transactions" {
		t.Errorf("hit %s %s", r.Method, r.Path)
	}
	raw := string(r.Body)
	if !strings.Contains(raw, `"precise_amount":99999999999999999999`) {
		t.Errorf("precise_amount must be sent as an exact JSON integer: %s", raw)
	}
	for _, forbidden := range []string{`"amount"`, `e+`, `"precise_amount":"`} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("request contains %q: %s", forbidden, raw)
		}
	}
	body := r.json(t)
	if body["inflight_expiry_date"] != "2027-01-02T03:04:05Z" {
		t.Errorf("expiry = %v; want UTC with second precision", body["inflight_expiry_date"])
	}
	if body["reference"] != "ref-1" || body["source"] != "@onchain" || body["inflight"] != true || body["precision"].(float64) != 1_000_000 {
		t.Errorf("body = %v", body)
	}
	for _, absent := range []string{"effective_date", "scheduled_for", "allow_overdraft", "skip_queue", "sources", "destinations"} {
		if _, present := body[absent]; present {
			t.Errorf("%s should be omitted when unset", absent)
		}
	}
}

func TestRecord_Validation(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{}))
	c := client(t, s)
	mod := func(f func(*RecordTransactionRequest)) RecordTransactionRequest { r := validTx(); f(&r); return r }
	tests := map[string]RecordTransactionRequest{
		"nil amount":      mod(func(r *RecordTransactionRequest) { r.PreciseAmount = nil }),
		"zero amount":     mod(func(r *RecordTransactionRequest) { r.PreciseAmount = big.NewInt(0) }),
		"negative amount": mod(func(r *RecordTransactionRequest) { r.PreciseAmount = big.NewInt(-5) }),
		"negative prec":   mod(func(r *RecordTransactionRequest) { r.Precision = -1 }),
		"no reference":    mod(func(r *RecordTransactionRequest) { r.Reference = " " }),
		"no currency":     mod(func(r *RecordTransactionRequest) { r.Currency = "" }),
		"no description":  mod(func(r *RecordTransactionRequest) { r.Description = "" }),
		"no source":       mod(func(r *RecordTransactionRequest) { r.Source = "" }),
		"no destination":  mod(func(r *RecordTransactionRequest) { r.Destination = "" }),
		"both splits": mod(func(r *RecordTransactionRequest) {
			r.Source, r.Destination = "", ""
			r.Sources = []Distribution{{Identifier: "a", Distribution: "50%"}}
			r.Destinations = []Distribution{{Identifier: "b", Distribution: "50%"}}
		}),
	}
	for name, req := range tests {
		if _, err := c.Transactions.Record(ctx(t), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", name, err)
		}
	}
	if s.count() != 0 {
		t.Errorf("%d invalid requests reached the server", s.count())
	}

	// A split on one side with a single counterparty is valid.
	ok := validTx()
	ok.Destination = ""
	ok.Destinations = []Distribution{{Identifier: "bln_a", Distribution: "70%"}, {Identifier: "bln_b", Distribution: "left"}}
	if _, err := c.Transactions.Record(ctx(t), ok); err != nil {
		t.Errorf("valid split rejected: %v", err)
	}
}

func TestRecord_DuplicateReferenceIsDetectable(t *testing.T) {
	// older server (0.13 style) and newer one (0.15 style)
	for _, body := range []string{
		`{"error":"transaction validation failed: reference ref-1 has already been used"}`,
		`{"error":"x","error_detail":{"code":"TXN_DUPLICATE_REFERENCE","message":"dup"}}`,
	} {
		s := newServer(t, rawReply(409, body))
		_, err := client(t, s).Transactions.Record(ctx(t), validTx())
		if !IsDuplicateReference(err) {
			t.Errorf("body %s: err = %v", body, err)
		}
	}
}

func TestTransactions_GetListRefund(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"transaction_id": "txn_1", "status": StatusApplied, "reference": "r"}))
	c := client(t, s)

	if tx, err := c.Transactions.Get(ctx(t), "txn_1"); err != nil || tx.Status != StatusApplied {
		t.Errorf("Get = %+v, %v", tx, err)
	}
	if r := s.last(); r.Path != "/transactions/txn_1" {
		t.Errorf("path = %s", r.Path)
	}
	if _, err := c.Transactions.GetByReference(ctx(t), "ref/with slash"); err != nil {
		t.Fatal(err)
	}
	if r := s.last(); r.Path != "/transactions/reference/ref%2Fwith%20slash" {
		t.Errorf("path = %s", r.Path)
	}
	if _, err := c.Transactions.Refund(ctx(t), "txn_1"); err != nil {
		t.Fatal(err)
	}
	if r := s.last(); r.Method != "POST" || r.Path != "/refund-transaction/txn_1" {
		t.Errorf("refund hit %s %s", r.Method, r.Path)
	}

	ls := newServer(t, jsonReply(200, []any{map[string]any{"transaction_id": "a"}, map[string]any{"transaction_id": "b"}}))
	lc := client(t, ls)
	out, err := lc.Transactions.List(ctx(t), 50, 100)
	if err != nil || len(out) != 2 {
		t.Fatalf("List = %v, %v", out, err)
	}
	if r := ls.last(); r.Path != "/transactions" || r.Query != "limit=50&offset=100" {
		t.Errorf("list hit %s?%s", r.Path, r.Query)
	}
	_, _ = lc.Transactions.List(ctx(t), 0, 0)
	if ls.last().Query != "" {
		t.Errorf("defaults must not add params, got %q", ls.last().Query)
	}
	if _, err := lc.Transactions.List(ctx(t), -1, 0); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("err = %v", err)
	}
}

func TestInflight_CommitVoid(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"transaction_id": "txn_1", "status": "INFLIGHT", "queued": true}))
	c := client(t, s)

	res, err := c.Transactions.Commit(ctx(t), "txn_1", nil, InflightOptions{})
	if err != nil || !res.Queued || res.TransactionID != "txn_1" || res.Status != StatusInflight {
		t.Fatalf("queued result = %+v, %v", res, err)
	}
	r := s.last()
	if r.Method != "PUT" || r.Path != "/transactions/inflight/txn_1" {
		t.Errorf("hit %s %s", r.Method, r.Path)
	}
	if b := r.json(t); b["status"] != "commit" || len(b) != 1 {
		t.Errorf("full commit body = %v (no amount means the full amount)", b)
	}

	if _, err := c.Transactions.Commit(ctx(t), "txn_1", big.NewInt(750_000), InflightOptions{Reference: "idem-1", SkipQueue: true}); err != nil {
		t.Fatal(err)
	}
	b := s.last().json(t)
	if b["status"] != "commit" || b["precise_amount"].(float64) != 750_000 || b["reference"] != "idem-1" || b["skip_queue"] != true {
		t.Errorf("partial commit body = %v", b)
	}

	if _, err := c.Transactions.Void(ctx(t), "txn_1", InflightOptions{}); err != nil {
		t.Fatal(err)
	}
	if b := s.last().json(t); b["status"] != "void" || len(b) != 1 {
		t.Errorf("void body = %v", b)
	}

	for _, amt := range []*big.Int{big.NewInt(0), big.NewInt(-1)} {
		if _, err := c.Transactions.Commit(ctx(t), "txn_1", amt, InflightOptions{}); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("amount %v: err = %v", amt, err)
		}
	}
}

func TestInflight_SkipQueueReturnsTheFullChildTransaction(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"transaction_id": "txn_2", "parent_transaction": "txn_1", "status": StatusApplied, "precise_amount": 5, "reference": "r"}))
	res, err := client(t, s).Transactions.Commit(ctx(t), "txn_1", nil, InflightOptions{SkipQueue: true})
	if err != nil || res.Queued || res.ParentTransaction != "txn_1" || res.PreciseAmount.Int64() != 5 {
		t.Errorf("res = %+v, %v", res, err)
	}
}

func TestBulk(t *testing.T) {
	s := newServer(t, jsonReply(201, map[string]any{"batch_id": "bat_1", "status": "applied", "transaction_count": 2}))
	c := client(t, s)

	a, b := validTx(), validTx()
	a.Reference, b.Reference = "r-a", "r-b"
	res, err := c.Transactions.RecordBulk(ctx(t), BulkRequest{Transactions: []RecordTransactionRequest{a, b}, Atomic: true})
	if err != nil || res.BatchID != "bat_1" || res.TransactionCount != 2 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	r := s.last()
	if r.Path != "/transactions/bulk" {
		t.Errorf("path = %s", r.Path)
	}
	body := r.json(t)
	if body["atomic"] != true || len(body["transactions"].([]any)) != 2 {
		t.Errorf("body = %v", body)
	}
}

func TestBulk_ValidationHappensBeforeAnythingIsSent(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{}))
	c := client(t, s)

	if _, err := c.Transactions.RecordBulk(ctx(t), BulkRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("empty err = %v", err)
	}
	dup := validTx()
	if _, err := c.Transactions.RecordBulk(ctx(t), BulkRequest{Transactions: []RecordTransactionRequest{dup, dup}}); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "reuses reference") {
		t.Errorf("duplicate err = %v", err)
	}
	bad := validTx()
	bad.PreciseAmount = nil
	good := validTx()
	good.Reference = "other"
	if _, err := c.Transactions.RecordBulk(ctx(t), BulkRequest{Transactions: []RecordTransactionRequest{good, bad}}); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "transaction 1") {
		t.Errorf("invalid member err = %v (the index of the bad entry should be reported)", err)
	}
	tooMany := make([]RecordTransactionRequest, maxBulk+1)
	for i := range tooMany {
		tooMany[i] = validTx()
		tooMany[i].Reference = "r" + big.NewInt(int64(i)).String()
	}
	if _, err := c.Transactions.RecordBulk(ctx(t), BulkRequest{Transactions: tooMany}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("too many err = %v", err)
	}
	if s.count() != 0 {
		t.Errorf("%d invalid bulk requests reached the server", s.count())
	}
}

// --- identities, monitors, metadata --------------------------------------------

func TestIdentities(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r recorded) {
		switch {
		case r.Method == "POST" && r.Path == "/identities":
			jsonReply(201, map[string]any{"identity_id": "idt_1", "identity_type": "individual", "first_name": "Ada", "dob": "1990-01-02T00:00:00Z", "created_at": "2026-11-24T10:00:00Z"})(w, r)
		case r.Method == "GET":
			jsonReply(200, map[string]any{"identity_id": "idt_1", "identity_type": "individual", "email_address": "ada@example.com"})(w, r)
		default:
			jsonReply(200, map[string]any{"message": "Identity updated successfully"})(w, r)
		}
	})
	c := client(t, s)

	dob := time.Date(1990, 1, 2, 0, 0, 0, 0, time.UTC)
	id, err := c.Identities.Create(ctx(t), CreateIdentityRequest{IdentityType: IdentityIndividual, FirstName: "Ada", LastName: "Lovelace", DOB: NewTime(dob), EmailAddress: "ada@example.com"})
	if err != nil || id.IdentityID != "idt_1" || id.DOB.Year() != 1990 {
		t.Fatalf("Create = %+v, %v", id, err)
	}
	body := s.last().json(t)
	if body["identity_type"] != "individual" || body["dob"] != "1990-01-02T00:00:00Z" {
		t.Errorf("body = %v", body)
	}
	if _, present := body["phone_number"]; present {
		t.Error("unset fields must be omitted")
	}

	if got, err := c.Identities.Get(ctx(t), "idt_1"); err != nil || got.EmailAddress != "ada@example.com" {
		t.Errorf("Get = %+v, %v", got, err)
	}

	if err := c.Identities.Update(ctx(t), "idt_1", UpdateIdentityRequest{City: "London"}); err != nil {
		t.Fatal(err)
	}
	r := s.last()
	if r.Method != "PUT" || r.Path != "/identities/idt_1" {
		t.Errorf("update hit %s %s", r.Method, r.Path)
	}
	if b := r.json(t); len(b) != 1 || b["city"] != "London" {
		t.Errorf("update must send only changed fields, got %v", b)
	}

	if _, err := c.Identities.Create(ctx(t), CreateIdentityRequest{IdentityType: "robot"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad type err = %v", err)
	}
}

func TestIdentities_TokenizeField(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"message": "Field tokenized successfully"}))
	c := client(t, s)
	if err := c.Identities.TokenizeField(ctx(t), "idt_1", "EmailAddress"); err != nil {
		t.Fatal(err)
	}
	if r := s.last(); r.Method != "POST" || r.Path != "/identities/idt_1/tokenize/EmailAddress" {
		t.Errorf("hit %s %s", r.Method, r.Path)
	}
	for _, field := range []string{"emailaddress", "Dob", "", "../x"} {
		if err := c.Identities.TokenizeField(ctx(t), "idt_1", field); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("field %q: err = %v", field, err)
		}
	}
	n := s.count()
	_ = c.Identities.TokenizeField(ctx(t), "idt_1", "Dob")
	if s.count() != n {
		t.Error("an unsupported field must not be sent")
	}
}

func TestBalanceMonitors(t *testing.T) {
	s := newServer(t, jsonReply(201, map[string]any{
		"monitor_id": "mon_1", "balance_id": "bln_1", "trigger": "edge", "condition_state": false, "created_at": "2026-11-24T10:00:00Z",
		"condition": map[string]any{"field": "balance", "operator": "<", "value": 100.5, "precision": 100, "precise_value": 10050},
	}))
	c := client(t, s)

	m, err := c.BalanceMonitors.Create(ctx(t), CreateBalanceMonitorRequest{
		BalanceID: "bln_1", Trigger: "edge", Description: "low balance",
		Condition: Condition{Field: "balance", Operator: "<", Value: 100.5, Precision: 100},
	})
	if err != nil || m.MonitorID != "mon_1" || m.Condition.PreciseValue != 10050 || m.ConditionState == nil || *m.ConditionState {
		t.Fatalf("Create = %+v, %v", m, err)
	}
	if r := s.last(); r.Path != "/balance-monitors" || r.json(t)["balance_id"] != "bln_1" {
		t.Errorf("hit %s %s", r.Method, r.Path)
	}
	if _, err := c.BalanceMonitors.Get(ctx(t), "mon_1"); err != nil {
		t.Fatal(err)
	}
	if got := s.last().Path; got != "/balance-monitors/mon_1" {
		t.Errorf("path = %s", got)
	}

	good := CreateBalanceMonitorRequest{BalanceID: "bln_1", Condition: Condition{Field: "balance", Operator: ">", Value: 1, Precision: 100}}
	for name, mod := range map[string]func(*CreateBalanceMonitorRequest){
		"no balance":   func(r *CreateBalanceMonitorRequest) { r.BalanceID = "" },
		"bad operator": func(r *CreateBalanceMonitorRequest) { r.Condition.Operator = "~=" },
		"no field":     func(r *CreateBalanceMonitorRequest) { r.Condition.Field = "" },
		"no precision": func(r *CreateBalanceMonitorRequest) { r.Condition.Precision = 0 },
	} {
		req := good
		mod(&req)
		if _, err := c.BalanceMonitors.Create(ctx(t), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestUpdateMetadata(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"meta_data": map[string]any{"status": "ok", "n": 1}}))
	c := client(t, s)

	out, err := c.UpdateMetadata(ctx(t), "txn_1", map[string]any{"status": "ok"})
	if err != nil || out["status"] != "ok" {
		t.Fatalf("out = %v, %v", out, err)
	}
	r := s.last()
	if r.Method != "POST" || r.Path != "/txn_1/metadata" {
		t.Errorf("hit %s %s", r.Method, r.Path)
	}
	if b := r.json(t); b["meta_data"].(map[string]any)["status"] != "ok" {
		t.Errorf("body = %v", b)
	}
	if _, err := c.UpdateMetadata(ctx(t), "txn_1", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("empty metadata err = %v", err)
	}
}
