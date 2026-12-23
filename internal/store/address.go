package store

// Address is what an organisation's receipts are made out to, for its
// bookkeeping. Keera does not keep it: it lives in the organisation's
// customer record at PostFinance. See https://docs.keera.ch/manage/billing/#billing-address.
type Address struct {
	// Name is the company, or the person, that pays.
	Name     string `json:"name"`
	Street   string `json:"street"`
	Postcode string `json:"postcode"`
	City     string `json:"city"`
	// Country is the ISO 3166 code, such as CH.
	Country   string `json:"country"`
	VATNumber string `json:"vat_number,omitempty"`
}
