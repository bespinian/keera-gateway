// The billing address an organisation's receipts are made out to. The
// sign-up screen and a new organisation ask for it, and Settings shows and
// changes it.
// See https://docs.keera.ch/manage/billing/#billing-address.

import { api } from "./api.js";
import { h, field, formModal } from "./ui.js";

// The ISO 3166 codes, which the browser names in the reader's language.
const countryCodes = [
  "AD", "AE", "AF", "AG", "AI", "AL", "AM", "AO", "AQ", "AR", "AS", "AT", "AU",
  "AW", "AX", "AZ", "BA", "BB", "BD", "BE", "BF", "BG", "BH", "BI", "BJ", "BL",
  "BM", "BN", "BO", "BQ", "BR", "BS", "BT", "BV", "BW", "BY", "BZ", "CA", "CC",
  "CD", "CF", "CG", "CH", "CI", "CK", "CL", "CM", "CN", "CO", "CR", "CU", "CV",
  "CW", "CX", "CY", "CZ", "DE", "DJ", "DK", "DM", "DO", "DZ", "EC", "EE", "EG",
  "EH", "ER", "ES", "ET", "FI", "FJ", "FK", "FM", "FO", "FR", "GA", "GB", "GD",
  "GE", "GF", "GG", "GH", "GI", "GL", "GM", "GN", "GP", "GQ", "GR", "GS", "GT",
  "GU", "GW", "GY", "HK", "HM", "HN", "HR", "HT", "HU", "ID", "IE", "IL", "IM",
  "IN", "IO", "IQ", "IR", "IS", "IT", "JE", "JM", "JO", "JP", "KE", "KG", "KH",
  "KI", "KM", "KN", "KP", "KR", "KW", "KY", "KZ", "LA", "LB", "LC", "LI", "LK",
  "LR", "LS", "LT", "LU", "LV", "LY", "MA", "MC", "MD", "ME", "MF", "MG", "MH",
  "MK", "ML", "MM", "MN", "MO", "MP", "MQ", "MR", "MS", "MT", "MU", "MV", "MW",
  "MX", "MY", "MZ", "NA", "NC", "NE", "NF", "NG", "NI", "NL", "NO", "NP", "NR",
  "NU", "NZ", "OM", "PA", "PE", "PF", "PG", "PH", "PK", "PL", "PM", "PN", "PR",
  "PS", "PT", "PW", "PY", "QA", "RE", "RO", "RS", "RU", "RW", "SA", "SB", "SC",
  "SD", "SE", "SG", "SH", "SI", "SJ", "SK", "SL", "SM", "SN", "SO", "SR", "SS",
  "ST", "SV", "SX", "SY", "SZ", "TC", "TD", "TF", "TG", "TH", "TJ", "TK", "TL",
  "TM", "TN", "TO", "TR", "TT", "TV", "TW", "TZ", "UA", "UG", "UM", "US", "UY",
  "UZ", "VA", "VC", "VE", "VG", "VI", "VN", "VU", "WF", "WS", "YE", "YT", "ZA",
  "ZM", "ZW",
];

/** regionNames names countries in the reader's language, or is null where
 *  the browser cannot. */
function regionNames() {
  try {
    return new Intl.DisplayNames([navigator.language, "en"], {
      type: "region",
    });
  } catch {
    return null;
  }
}

/** countryName is a country's name in the reader's language, or its code. */
export function countryName(code) {
  const names = regionNames();
  return (names && names.of(code)) || code;
}

/** countrySelect picks a country by name. Its value is the two-letter code,
 *  CH unless code says otherwise. */
function countrySelect(code) {
  const names = regionNames();
  const name = (c) => (names && names.of(c)) || c;
  // A code the list lacks, saved before, still shows.
  const codes =
    !code || countryCodes.includes(code)
      ? countryCodes
      : [...countryCodes, code];
  const options = codes
    .map((c) => [c, name(c)])
    .sort((x, y) => x[1].localeCompare(y[1]))
    .map(([c, n]) => h("option", { value: c }, n));
  const select = h(
    "select",
    { class: "select", autocomplete: "country" },
    options,
  );
  select.value = code || "CH";
  return select;
}

/** addressFields asks for an address, filled in from a. value() is the
 *  address, or null with every line empty. It throws, after focusing the
 *  line, when a needed one is missing. */
export function addressFields(a) {
  a = a || {};
  const input = (key, props) =>
    h("input", {
      class: "input",
      maxlength: 100,
      value: a[key] || "",
      ...props,
    });
  const name = input("name", {
    placeholder: "Acme AG",
    autocomplete: "organization",
  });
  const street = input("street", {
    placeholder: "Bahnhofstrasse 1",
    autocomplete: "street-address",
  });
  const postcode = input("postcode", {
    placeholder: "8001",
    maxlength: 40,
    autocomplete: "postal-code",
  });
  const city = input("city", {
    placeholder: "Zürich",
    autocomplete: "address-level2",
  });
  const country = countrySelect(a.country);
  const vat = input("vat_number", { placeholder: "CHE-123.456.789 MWST" });
  const needed = [
    [name, "the company or person that pays"],
    [street, "the street"],
    [postcode, "the postcode"],
    [city, "the city"],
  ];
  const el = h(
    "div",
    {},
    field("Company or name", name),
    field("Street and number", street),
    h(
      "div",
      { class: "grid grid-2" },
      field("Postcode", postcode),
      field("City", city),
    ),
    field("Country", country),
    field("VAT number", vat, "Optional."),
  );
  const value = () => {
    // The country always has a value, so it does not count here.
    const all = [...needed.map(([i]) => i), vat];
    if (all.every((i) => !i.value.trim())) return null;
    for (const [i, what] of needed) {
      if (!i.value.trim()) {
        i.focus();
        throw new Error(`Enter ${what}, or leave the whole address empty.`);
      }
    }
    return {
      name: name.value.trim(),
      street: street.value.trim(),
      postcode: postcode.value.trim(),
      city: city.value.trim(),
      country: country.value,
      vat_number: vat.value.trim(),
    };
  };
  return { el, value };
}

/** editAddress changes an organisation's billing address, a being the one
 *  it has now. */
export function editAddress(ctx, orgID, a) {
  const fields = addressFields(a);
  formModal({
    title: "Billing address",
    body: h(
      "form",
      {},
      h(
        "p",
        { class: "hint" },
        "Receipts are made out to this address, from the next payment on. " +
          "Leave every line empty to remove it.",
      ),
      fields.el,
    ),
    done: "Billing address saved",
    ctx,
    submit: async () => {
      await api.updateCredit(orgID, { billing_address: fields.value() });
    },
  });
}
