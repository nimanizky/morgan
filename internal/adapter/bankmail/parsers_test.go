package bankmail

import (
	"errors"
	"os"
	"testing"

	"github.com/nimanizky/morgan/internal/adapter/mailsource"
	"github.com/nimanizky/morgan/internal/core/domain"
)

func parse(t *testing.T, name string) domain.Parsed {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/emails/example/" + name)
	if err != nil {
		t.Fatal(err)
	}
	m, err := mailsource.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ExampleBank{}.Parse(m)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExampleBank(t *testing.T) {
	cc := parse(t, "cc-purchase.eml").Payment
	if cc.Account != "jenius-cc" || cc.Amount != 50000 || cc.Merchant != "SHOPEE.CO.ID" || cc.Ref != "REF001" {
		t.Errorf("cc = %+v", cc)
	}
	tf := parse(t, "topup-gopay.eml").Payment
	if tf.Account != "jago" || tf.Counterparty != "gopay" || tf.Amount != 500000 {
		t.Errorf("transfer = %+v", tf)
	}
	bill := parse(t, "cc-bill.eml").CardStatement
	if bill.AmountDue != 1250000 || bill.MinimumDue != 125000 || bill.DueDate.Day() != 15 {
		t.Errorf("bill = %+v", bill)
	}
}

func TestParseRupiah(t *testing.T) {
	for in, want := range map[string]int64{
		"Rp 1.250.000": 1250000, "Rp1.250.000,00": 1250000, "IDR 42,000.00": 42000,
		"Rp. 50.000": 50000, "Total Rp75.000.": 75000, "rp 500": 500,
	} {
		got, err := domain.ParseRupiah(in)
		if err != nil || got != want {
			t.Errorf("ParseRupiah(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
}

func TestJeniusCreditCard(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/emails/jenius/cc-transaction.eml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := mailsource.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !(Jenius{}).Match(m) {
		t.Fatalf("no match for sender %q", m.From)
	}
	p, err := Jenius{}.Parse(m)
	if err != nil {
		t.Fatal(err)
	}
	pay := p.Payment
	if pay.Account != "jenius-cc" || pay.Amount != 37125 ||
		pay.Merchant != "GRAB* A-TESTORDER000000 6280000000000ID" ||
		pay.OccurredAt.Format("2006-01-02 15:04:05 -0700") != "2026-12-11 11:09:34 +0700" {
		t.Errorf("payment = %+v", pay)
	}
}

func msg(from, subject, html string) domain.Message {
	return domain.Message{From: from, Subject: subject, Text: "-", HTML: html}
}

func TestJago(t *testing.T) {
	j := Jago{Owner: "TEST USER"}
	m := msg("noreply@jago.com", "Kamu telah melakukan transfer",
		"<p>Ke</p><p>TEST USER</p><p>Bank SMBC Indonesia • 900</p><p>Jumlah</p><p>Rp3.000.000</p><p>Tanggal transaksi</p><p>01 December 2026 07:12 WIB</p>")
	p, err := j.Parse(m)
	if err != nil {
		t.Fatal(err)
	}
	if pay := p.Payment; pay.Counterparty != "jenius" || pay.Amount != 3000000 || pay.OccurredAt.Day() != 1 {
		t.Errorf("transfer = %+v", pay)
	}
	m = msg("noreply@jago.com", "Kamu telah membayar ke 005 - TOKO",
		"<p>Ke</p><p>005 - TOKO</p><p>Jumlah</p><p>Rp 25.000</p><p>Tanggal Transaksi</p><p>25 November 2026, 13:13 WIB</p>")
	if p, err = j.Parse(m); err != nil || p.Payment.Merchant != "TOKO" || p.Payment.Amount != 25000 {
		t.Errorf("pay = %+v, %v", p.Payment, err)
	}
	_, err = j.Parse(msg("noreply@jago.com", "Pemindahan dana antar Kantong", ""))
	if !errors.Is(err, domain.ErrIgnore) {
		t.Errorf("pocket move: %v", err)
	}
	_, err = j.Parse(msg("noreply@jago.com", "Kamu telah menerima sejumlah uang", "<p>Dari: 1</p>"))
	if !errors.Is(err, domain.ErrNeedsReview) {
		t.Errorf("money in without amount: %v", err)
	}
}

func TestBCA(t *testing.T) {
	body := "<p>Merchant / ATM</p><p>:</p><p>TOKO</p><p>Pada Tanggal</p><p>:</p><p>06-12-2026 17:48:57 WIB</p><p>Sejumlah</p><p>:</p><p>Rp116.910,00</p>"
	p, err := BCA{}.Parse(msg("kartukreditbca@bca.co.id", "Credit Card Transaction Notification", body))
	if err != nil || p.Payment.Amount != 116910 || p.Payment.Merchant != "TOKO" {
		t.Errorf("charge = %+v, %v", p.Payment, err)
	}
	p, err = BCA{}.Parse(msg("kartukreditbca@bca.co.id", "Credit Card Reversal/Void Transaction Notification", body))
	if err != nil || p.Reversal == nil || p.Reversal.Amount != 116910 {
		t.Errorf("reversal = %+v, %v", p.Reversal, err)
	}
}
