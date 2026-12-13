# LeadKart import workbook v1

This is the contract between whatever builds an import workbook (a MARG exporter today, Tally later) and the importer (`cmd/import-workbook`). The sheet and column names below are exact. `cmd/import-workbook/workbook/layout.go` carries the same tables, and a test fails if the two differ.

## The file

- The workbook is an `.xlsx` file. No other format is read.
- The sheets are, in link order: Suppliers, Products, Batches, Customers, Open bills. A link only points at an earlier sheet.
- Each sheet is imported on its own, as one or more bulk-import kinds, each its own import (see "How sheets land").
- Unknown sheets and unknown columns are ignored with a warning. Missing optional columns are fine.
- A known column that appears twice in a sheet's header refuses that sheet, naming the column. An unknown column that appears twice is ignored with a warning.
- Merged cells read only in their top-left cell. The importer warns once per merged range, naming it.
- A missing `Source key` column or a missing name column refuses that sheet only, not the workbook. Open bills has no name column: `Bill number` is optional, so a sheet without it is read (an opening difference has none, an on-account entry's is optional, and a bill without one lands incomplete).
- Importer columns hold values, never formulas. A formula cell with no stored value reads as empty, and the importer names the sheet and cell in a warning. It never sends formula text.
- `Notes` and `Filled from` are information columns. They are never sent to the server. The importer writes its own notes and the server's notes into the result workbook.

## How sheets land

The layout is unchanged: a sheet lands as one or more bulk-import kinds, in link order, and the importer routes each row. Every (sheet, kind) is one import with its own import id, `assume_keys` and result lines; the result workbook shows one row per source row, with the outcomes of its kinds merged: the worst state wins (to fix, then incomplete, then created, then already there) and the reasons are joined.

| Sheet | Kind | Route | Rows | Carries |
|---|---|---|---|---|
| Suppliers | `suppliers` | `/api/v1/purchase/suppliers/bulk` | every row | every column |
| Products | `products` | `/api/v1/inventory/products/bulk` | every row | every column |
| Batches | `batches` | `/api/v1/inventory/batches/bulk` | every row | every column |
| Customers | `customers` | `/api/v1/crm/customers/bulk` | every row | every column but `Credit limit` and `Terms (days)` |
| Customers | `customer_accounts` | `/api/v1/orders/customer-accounts/bulk` | every row, after its customer | `Source key`, `Credit limit`, `Terms (days)` |
| Open bills | `opening_receivables` | `/api/v1/orders/opening-receivables/bulk` | `Party kind` Customer | every column but `Party kind` |
| Open bills | `opening_payables` | `/api/v1/purchase/opening-payables/bulk` | `Party kind` Supplier | every column but `Party kind` |

The `opening_bills` in the Open bills heading is the sheet's key in this document, not a bulk-import kind; likewise `customers` on the Customers heading names the sheet, and is also the CRM kind its rows land as first.

A customer account's parent is the customer of the same `Source key`; a bill's parent is the customer account (receivable) or the supplier (payable) its `Party key` names. A customer held to fix leaves its account waiting for it, and the account lands when the customer is retried.

An Open bills row whose `Party kind` is blank or neither Customer nor Supplier is held by neither kind: the importer never sends it and answers it to fix itself, `party_kind` `required` (blank) or `invalid`.

### A row that only lacks data lands

A row is held (to fix) only when landing it would corrupt data: an identity clash (`clashes_with`, `duplicate_in_workbook`, a Source key that cannot be a key), a link to a parent that is not there (`waiting_for`, `parent_dismissed`), or a value that is wrong rather than missing (`invalid`, `too_long`, `invalid_characters`). A row that only lacks data lands incomplete: the record names each gap in `missing_fields` with what it blocks, the result line carries a note for each value it dropped, and a company admin fills the gap later through the record's own edit (owner, 2026-12-14). So a batch without its number, a batch whose opening stock is a fraction (its stock the gap `opening_stock`) and a supplier without a state all land.

## Read me

The `Read me` sheet holds one label per row: the label in column A, its value in column B.

| Label | Value |
|---|---|
| `Workbook version` | `1`. The importer refuses any other version. |
| `Source system` | The system the data came from, for example MARG. |
| `Financial year` | The financial year of the export, for example 2026-27. |
| `Cut-over date` | The date opening stock and open bills are as of. |

## Value formats

- Text cells are trimmed of surrounding whitespace, source keys included.
- Dates are ISO `YYYY-MM-DD` or Excel dates. Expiry is a month, `YYYY-MM`.
- Money is in rupees with at most 2 decimals. Indian digit grouping (`1,23,456.50`) and the `₹` sign are accepted in text cells. A negative amount is kept.
- Whole numbers have no decimals.
- An Excel number reads as Excel shows it: rounded to 15 significant digits (so `0.1+0.2` reads `0.3`). A number with a percent format reads as its percent (`0.12` formatted `0%` reads `12`).
- Excel dates follow the workbook's date system, 1900 or 1904. An ISO date-time in a text cell reads as its date.
- An Excel error value (`#N/A`, `#REF!`, `#VALUE!`, `#DIV/0!`, `#NAME?`, `#NUM!`, `#NULL!`) reads as empty, with a warning on its cell.
- Yes/No columns read `Yes` or `No`; an Excel TRUE/FALSE reads as yes/no there, and as `TRUE`/`FALSE` in any other column.
- Choice columns read one of the listed values. The importer warns on any other value and sends it; the server decides.
- HSN, mobile, PIN and GSTIN are text. The importer turns an Excel number into its digits (no decimals, no exponent). For HSN it warns that a leading zero may have been lost (an Indian PIN or mobile never starts with 0, and a GSTIN holds letters).
- The server parses and judges every value. The importer only undoes Excel formatting.

## Source key

Every sheet starts with `Source key`: required, opaque, at most 200 characters, unique within its sheet and stable across exports, so that running a workbook again is safe. The exporter keeps it stable. For MARG it is the MARG code, and a batch's key is `<item>|<batch>|<expiry>|<mrp>`. Keys are unique per kind only: product `1001` and supplier `1001` can both exist, and so can a customer's bill and a supplier's bill of one Open bills sheet. A link column (`Product key`, `Manufacturer key`, `Contract manufacturer key`, `Party key`) names a source key on its parent sheet.

Only `Source key` and each sheet's name column are required. Open bills has no name column: only its `Source key` is required.

## Dry run of the whole workbook

A dry run writes nothing, so a sheet's dry run cannot see the rows earlier sheets would land. Each dry-run chunk may carry `assume_keys` (ADR 0081): the source keys, per kind, that the run takes as landed. At most 1,500 keys a chunk, all kinds together (more is `400 import_request_invalid`, `errors: {assume_keys: ["too_many"]}`), so the importer sends only what the chunk needs, never a whole earlier sheet:

- the parent keys its rows reference that passed the earlier sheets' dry runs, per link column (a Batches chunk: the `Product key` and `Manufacturer key` values of its rows; a Products chunk: its `Contract manufacturer key` values; an Open bills chunk: its `Party key` values, each of the kind of its party; a Customers account chunk: its own keys, as customers);
- the keys of its own sheet that passed earlier chunks of this sheet and that this chunk repeats (the server answers the repeat `duplicate_in_workbook`).

The bound is per link column: a chunk of 500 rows references at most 500 parents in each of its link columns (two on Batches, one on Products and Open bills) and repeats at most 500 of its own keys, so the worst chunk, a full Batches chunk, needs 1,500 and the cap always fits. The keys count toward the 1 MiB body limit like the rows (`413 import_chunk_too_large`); a chunk with long keys is sent in fewer rows. A commit never carries `assume_keys`: it sees what earlier commits landed.

### Unique values across chunks: `assume_taken`

A sheet goes in chunks of at most 500 rows, and a unique value can repeat across them: a customer's phone, a supplier's GSTIN (an active row), a product's SKU, a batch number under its product, an opening bill's natural key (party, bill number, bill date), a numbered on-account entry's (the same) or a party's one opening difference. A commit sees the earlier chunk's record; a dry run lands nothing, so without help it would call the repeat created. Go judges the values, the importer only carries them (owner, 2026-12-14):

- every created or incomplete row's answer names the values it takes, `takes`: opaque strings the importer never reads;
- a chunk carries `assume_taken`, `{value: source_key}`: the values its rows take that an earlier chunk of the same import took, each with the row that took it first. Go answers such a row `to_fix` `clashes_with` with `ref` naming that row, as it answers a repeat inside one chunk (a customer's phone instead lands blanked, below). On a dry run the earlier row stands for the record it would land; on a commit the record decides and the reason names it too (`record_id`), and Go names the earlier row only when that record is the one this import landed under its key (a claim against another import's or a hand-made record names the record alone);
- the importer learns a chunk's values from its first dry-run answer, so a dry-run chunk whose rows take a value an earlier chunk took is sent a second time with them. It also cuts a chunk so that its rows and every value they could send back fit the body limit, and the commit sends the same chunks with the values the earlier commits took.

At most 500 values a chunk (one per row; more is `400 import_request_invalid`, `errors: {assume_taken: ["too_many"]}`), each at most 8 KiB (`["too_long"]`). The dry run and the commit of one workbook against one company then answer every row alike, the repeat naming the first row by its source key on both.

Two costs follow. A dry-run chunk that holds a repeat across chunks, or that is cut to fit the values it could send back, costs one more request against the company's bulk import budget (the importer waits out a `429`), so a large workbook's dry run may run a little slower. And a run resumed after a failed commit answers the rows the earlier run landed `already_there`, which take nothing: a later chunk's repeat of one of them then names the record (`record_id`, or for a phone the lead) rather than its row, on the dry run and the commit of the re-run alike.

### A phone another customer keeps

One phone is one customer, but an import never holds a row only for its phone (owner, 2026-12-14). The first to claim a phone keeps it: a lead of the company that holds it, or else the first row of the import that carries it (an earlier chunk's row through `assume_taken`). A later Customers row with that phone lands without it, `incomplete` with `phone` a gap, and carries the note `phone_shared_blanked` on `phone`: `original` is the phone as the file had it, `ref` names the row that kept it, or, when no row of the import did, `record_id` names the lead. The dry run and the commit answer the same. A row with any other reason to fix stays to fix. Adding or editing a lead by hand still refuses a phone another lead holds (`409`).

## When a sheet fails

Both importers send every sheet's dry run first, in link order, then every sheet's commit in the same order, with the same chunks and import ids. They differ on a failure (Go answering a chunk with a failure, or with an answer that is not the contract):

- The command-line importer (`cmd/import-workbook`) stops the whole run: a failed dry run stops it before any commit, a failed commit stops it there (a re-run answers the rows already landed `already_there`; a repeat across chunks of one of those rows then names its record, not its row: see `assume_taken` above).
- The in-app whole-workbook import stops only the sheets that depend on the failed one: the sheets whose rows name a key of it, and in turn the sheets that depend on those. The other sheets go on, and each stopped sheet names the sheet that stopped it. A sheet that is refused, that the person may not import or that has no rows is not sent and stops nothing: Go judges the keys its dependents name (`waiting_for`). A network failure, a timeout, a `5xx` or a `429` leaves the chunk unanswered and pauses the whole run until it is retried with the same `X-Command-Id`.

## Suppliers (`suppliers`)

| Column | Member | Type | Required |
|---|---|---|---|
| `Source key` | `source_key` | text | Yes |
| `Name` | `name` | text | Yes |
| `Kind` | `kind` | choice: Manufacturer, Supplier, Packing, Other |  |
| `Address 1` | `address_1` | text |  |
| `Address 2` | `address_2` | text |  |
| `Address 3` | `address_3` | text |  |
| `City` | `city` | text |  |
| `PIN` | `pincode` | text |  |
| `State` | `state` | text |  |
| `GSTIN` | `gstin` | text |  |
| `PAN` | `pan` | text |  |
| `Drug licence` | `drug_licence` | text |  |
| `Manufacturing licence` | `mfg_licence` | text |  |
| `Mobile` | `phone` | text |  |
| `Email` | `email` | text |  |
| `Payment terms (days)` | `payment_terms_days` | whole |  |
| `Status` | `status` | choice: Active, Inactive |  |
| `Notes` |  | text |  |
| `Filled from` |  | text |  |

Defaults: `Kind` is Supplier when empty. `State` is a state name or a GST state code. A supplier with neither a `GSTIN` nor a `State` lands incomplete, `state` in its missing fields: goods may come in from it, but no bill, debit note or job-work challan is made until its state is set (PATCH the supplier). A `State` that names no state, with no valid `GSTIN` to settle it, is sent back to be fixed (`state` `invalid`). Missing licences never block editing other details.

## Products (`products`)

| Column | Member | Type | Required |
|---|---|---|---|
| `Source key` | `source_key` | text | Yes |
| `Name` | `name` | text | Yes |
| `SKU` | `sku` | text |  |
| `Packing` | `pack_size` | text |  |
| `Dosage form` | `dosage_form` | text |  |
| `HSN` | `hsn_code` | text |  |
| `GST %` | `gst_percent` | text |  |
| `Own brand` | `own_brand` | yesno |  |
| `Status` | `status` | text |  |
| `Category` | `category` | text |  |
| `Salt / composition` | `composition` | text |  |
| `Drug schedule` | `drug_schedule` | text |  |
| `Sale rate (₹)` | `default_sale_rate` | money |  |
| `Contract manufacturer` | `manufacturer` | text |  |
| `Contract manufacturer key` | `manufacturer_key` | text |  |
| `Notes` |  | text |  |
| `Filled from` |  | text |  |

Defaults: `SKU` is the source key when empty. `Drug schedule` is the schedule class name. `Contract manufacturer` is information unless it matches a supplier by source key or exact name; `Contract manufacturer key` is that supplier's key. `GST %` picks the company's active GST rate of that percent: a new company starts with the GST 2.0 slabs 0, 5, 18 and 40% (owner decision 2026-12-11); a product at a percent the company has no active rate for (12 or 28, retired) lands incomplete (`gst_rate_id`), and the importer's summary warns of every such percent with its row count (a `--dry-run` shows it before anything lands). Just after a company registers, its settings may not be seeded yet (the GST rates read at policy version 0): the importer then refuses a commit before it sends anything, saying to run it again in a minute; a `--dry-run` goes on with a warning.

## Batches (`batches`)

| Column | Member | Type | Required |
|---|---|---|---|
| `Source key` | `source_key` | text | Yes |
| `Product key` | `product_key` | text |  |
| `Batch number` | `batch_number` | text | Yes |
| `Expiry (YYYY-MM)` | `expiry` | month |  |
| `Mfg date` | `manufacture_date` | date |  |
| `MRP (₹)` | `mrp` | money |  |
| `Purchase rate (₹)` | `purchase_price` | money |  |
| `Opening stock` | `opening_stock` | whole |  |
| `Manufacturer` | `manufacturer_name` | text |  |
| `Manufacturer key` | `manufacturer_key` | text |  |
| `Manufacturing licence` | `manufacturing_licence_number` | text |  |
| `Notes` |  | text |  |
| `Filled from` |  | text |  |

A batch names its product by `Product key`. `Manufacturer` and `Manufacturer key` link to a supplier when one matches and otherwise stay text. `Mfg date` is optional on every batch. `Opening stock` is a whole number; a fraction lands the batch incomplete with no stock, never rounded: `opening_stock` is its gap (the batch keeps the value as the file had it) and a note quotes it (`opening_stock` `not_whole`); any stock movement on the batch counts the stock in and ends the gap. Text that is no number is sent back to be fixed. The `Batch number` column must be present, but a row with an empty cell lands incomplete (`batch_number` in its missing fields), keyed by its `Source key` (two such rows of one product both land): its stock counts, but it is never reserved, sold, invoiced or dispatched until its number is set (PATCH the batch, once; a number another batch of the product has is refused).

## Customers (`customers`)

| Column | Member | Type | Required |
|---|---|---|---|
| `Source key` | `source_key` | text | Yes |
| `Name` | `name` | text | Yes |
| `Contact name` | `contact_person` | text |  |
| `Address 1` | `address_line1` | text |  |
| `Address 2` | `address_line2` | text |  |
| `City` | `city` | text |  |
| `District` | `district` | text |  |
| `PIN` | `pincode` | text |  |
| `State` | `state` | text |  |
| `GSTIN` | `gstin` | text |  |
| `PAN` | `pan` | text |  |
| `Drug licence numbers` | `drug_licence_numbers` | text |  |
| `Mobile` | `phone` | text |  |
| `Email` | `email` | text |  |
| `Credit limit (₹)` | `credit_limit` | money |  |
| `Terms (days)` | `terms_days` | whole |  |
| `Business type` | `business_type` | text |  |
| `Medicine system` | `medicine_system` | text |  |
| `Owner mobile` | `owner_mobile` | text |  |
| `Owner email` | `owner_email` | text |  |
| `Notes` |  | text |  |
| `Filled from` |  | text |  |

The customer `Name` is the lead's title. `Contact name` is the person to speak to. A customer without a mobile number is identified by its source key.

The full header, in order: `Source key`, `Name`, `Contact name`, `Address 1`, `Address 2`, `City`, `District`, `PIN`, `State`, `GSTIN`, `PAN`, `Drug licence numbers`, `Mobile`, `Email`, `Credit limit (₹)`, `Terms (days)`, `Business type`, `Medicine system`, `Owner mobile`, `Owner email`, `Notes`, `Filled from`. `Owner mobile` and `Owner email` were added within version 1 and are optional: a workbook without either column is read as before (the version stays `1`).

### The customer's owner

`Owner mobile` and `Owner email` name the team member who owns the customer: by the mobile on the member's membership in this company (an Indian mobile, as people write it), and by the member's sign-in email (case ignored). Only a current member matches: one who left the company never does. A mobile matches only when an admin set it (an administrator, LeadKart staff, the team import, or whoever added the member with it); a number a member typed into their own profile names nobody until an admin saves it.

- A member holds the value: the customer is assigned to them as it lands. Its assignment history records the import as the reason.
- Both columns name members, and different ones: the email wins. The row gets the note `owner_conflict` on `owner_mobile`.
- Nobody holds the value yet: the customer lands unowned and waits for that member. The row gets the note `no_member` on the column, quoting the value masked (`****NNNN` for a mobile, `r***@domain` for an email). When a member with that mobile or email joins the company (a team import or an added user), is given that mobile by an admin, returns, or has their sign-in email changed to it by an admin, an approver or LeadKart staff, the customer is assigned to them. A customer someone assigned by hand meanwhile keeps that owner.
- A value that is no mobile or no email is noted `invalid` (quoted masked the same way) and left out. It never holds the row.

The dry run answers the same as the commit: the same assignment, the same notes.

A customer with no owner after the import misses `owner`: it is in the row's and the customer's `missing_fields` (it blocks nothing) and in the "Complete your data" counts (`GET /crm/leads?missing=owner` lists them). It drops out as soon as the customer has an owner, whatever assigned it. A row that lands a customer without an owner answers `incomplete`, with `owner` among its gaps.

## Open bills (`opening_bills`)

| Column | Member | Type | Required |
|---|---|---|---|
| `Source key` | `source_key` | text | Yes |
| `Party kind` | `party_kind` | choice: Customer, Supplier |  |
| `Party key` | `party_key` | text |  |
| `Entry` | `entry` | choice: Bill, Opening difference, On-account receipt, On-account payment |  |
| `Bill number` | `bill_number` | text |  |
| `Bill date` | `bill_date` | date |  |
| `Due date` | `due_date` | date |  |
| `Bill amount (₹)` | `bill_amount` | money |  |
| `Open amount (₹)` | `open_amount` | money |  |
| `Notes` |  | text |  |
| `Filled from` |  | text |  |

Defaults: `Entry` is Bill when empty. `Party kind` says whether `Party key` names a customer or a supplier. `Open amount (₹)` is positive when the party is owed to us or we owe them, and negative for an advance. There is one `Opening difference` entry per party whose ledger total differs from the sum of its open bills and on-account entries.

**A bill without a number** (owner, 2026-12-14). MARG keeps some bills without a number (invoice type I). Such a row lands, incomplete: `bill_number` is in its `missing_fields` (it blocks nothing), so the company can fill it in later (Complete your data counts it; the number is set once, never changed, and refused when the party already has a bill of that number and date), and no number is made up. Until then its due reminder names it by its date ("Opening bill of 10 Apr 2026 (no number)"). It is posted once by its `Source key` only: two bills of one party without a number both land, on one date too.

**On-account entries** (owner, 2026-12-14). A receipt or payment the old books never set against a bill (MARG writes it as bill `*`, invoice type O) is not a bill: it is an `On-account receipt` on a Customer row (money the customer paid us) or an `On-account payment` on a Supplier row (money we paid the supplier). It lands as a credit on the party's account: it counts in the party's balance, is never due, aged or reminded of, and no payment is ever set against it (applying it to a bill after the cut-over is a later feature). The two sides read it as they read a negative opening: a customer's on-account receipt covers the customer's open opening bills, oldest due first, in the ageing, overdue and reminders (no receipt is recorded against them); a supplier's on-account payment stays on account, the supplier's opening bills stay due in full, and their due reminder says how much credit with that supplier (advances, on-account payments, debit notes) is not yet applied. Each fault goes to the Import inbox, with a reason on its member, unless the table says otherwise:

| Member | Rule for an on-account entry |
|---|---|
| `entry` | Matches the party kind: `On-account receipt` on a Supplier row, or `On-account payment` on a Customer row, is invalid. |
| `bill_number` | The voucher reference. Optional; at most 100 characters. |
| `bill_date` | The voucher date. Required; not after the company's business day, as for a bill. |
| `due_date` | Does not apply: a value is left out with a note (`not_applicable`) and the row still lands. |
| `bill_amount` | Does not apply: a value is left out with a note (`not_applicable`) and the row still lands. |
| `open_amount` | Required and below zero: an on-account entry is a credit. Zero or above is invalid. |

The exporter keeps each party's control total: its open bills, its on-account entries and its `Opening difference` add up to its ledger balance.

Each opening is posted once (final review I1): a bill with a `Bill number` once per party, number and `Bill date` (bill numbers repeat across financial years; the date tells them apart), an on-account entry with a `Bill number` once per party, number and date too, an `Opening difference` once per party. A bill or an on-account entry without a `Bill number` has no such key: only its `Source key` protects it. A row naming one already posted under another `Source key` (a repeated key suffixed `#2`, or a re-export whose key changed) goes to the Import inbox as clashing with that opening, never posted twice. A dry run compares each row with the openings already posted, with the rows of its own chunk and, through `assume_taken`, with the rows of earlier chunks, so it answers a repeat as the commit does. A `Bill date` after the company's business day is invalid.
