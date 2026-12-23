# leadkart-import

The workbook importer: it lands a v1 import workbook (`docs/import/workbook-v1.md`, ADR 0081) in one
company through the API's bulk routes. Build it with `task import:workbook` (into `bin/`).

## Usage

This is `leadkart-import -h`, word for word:

```text
usage: leadkart-import --company <slug> --workbook <file.xlsx> [--dry-run] [--reason "<text>"]

Lands a v1 import workbook (docs/import/workbook-v1.md) in one company, sheet by sheet: every
sheet's dry run first, then the commits. It prints each sheet's counts and writes
<workbook>.result.xlsx beside the workbook (<workbook>.dry-run.result.xlsx for a dry run), one
row per source row with what it became.

Modes (credentials come from the environment only; a credential flag is a usage error):
  Operator mode  LEADKART_OPERATOR_EMAIL and LEADKART_OPERATOR_PASSWORD: a LeadKart operator
                 imports through a 60-minute impersonation session; --reason is required.
                 If the admin variables are set too, the operator credentials are used.
  Admin mode     LEADKART_ADMIN_EMAIL and LEADKART_ADMIN_PASSWORD: the company's admin signs
                 in to the company; --reason is ignored.

Signing in ends this account's other session (one device per login).

Environment:
  LEADKART_API_URL            the Go API's address, e.g. https://api.example.com; https only,
                              plain http only to localhost, 127.0.0.1 or ::1
  LEADKART_OPERATOR_EMAIL     operator mode: the operator's email
  LEADKART_OPERATOR_PASSWORD  operator mode: the operator's password
  LEADKART_ADMIN_EMAIL        admin mode: the company admin's email
  LEADKART_ADMIN_PASSWORD     admin mode: the company admin's password

Flags:
  --company <slug>     the company's slug (required)
  --workbook <file>    the v1 workbook, .xlsx (required)
  --dry-run            dry runs only: nothing is written
  --reason "<text>"    operator mode: the impersonation session's audit reason (at least 10 characters)
  -h, --help           this help

Exit codes: 0 done, 1 failed or cancelled (Ctrl+C), 2 a usage error.
```

## A synthetic workbook

Tests and end-to-end runs use only workbooks the generator writes (no real customer data):

```sh
go run ./cmd/import-workbook/workbooktest/gentest -seed 20261209 -out D:/tmp/wb-http/synthetic-v1.xlsx
```

`-problems=false` drops the one row of each problem class; `-suppliers`, `-products`,
`-batches-per-product`, `-customers` and `-bills-per-party` set the size.
