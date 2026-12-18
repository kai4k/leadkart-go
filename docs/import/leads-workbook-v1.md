# Leads workbook v1

The company's leads, as a spreadsheet the importer reads and sends to `POST /api/v1/crm/leads/bulk` in chunks
(1 to 500 rows). It is a second workbook beside `workbook-v1.md`: one sheet per kind, one (sheet, kind) one
import. Every value is a string; Go parses it. Gate `crm.leads.import`.

## Sheet Leads (kind `leads`)

| Column | Meaning |
|---|---|
| `source_key` | The exporter's stable key of the lead, at most 200 characters; required. Leads and customers share one key space: a key a customer has is `already_there`. |
| `name` | The lead's name, at most 200 characters; required. |
| `contact_person`, `phone`, `email`, `address_line1`, `address_line2`, `city`, `district`, `pincode`, `state`, `gstin`, `pan`, `drug_licence_numbers`, `business_type`, `medicine_system` | As the Customers sheet of `workbook-v1.md`. One phone is one lead: a phone a lead of the company holds, or an earlier row carries, is `to_fix` (`clashes_with`). |
| `has_drug_licence`, `has_gst` | Yes or No. |
| `order_value` | Below 5000, Upto 25000, Upto 50000 or Above 50000. |
| `buy_timeline` | Within week, Within 15 days or Within month. |
| `product_ranges`, `dosage_forms` | Up to 20 values each, split by `;` or `,`. |
| `stage` | new, contacted, interested, negotiation, converted or lost. Blank is new; any other value is `to_fix` (`invalid`). |
| `temperature` | hot, warm, cold or dead. Blank is warm; any other value is `to_fix` (`invalid`). |
| `lost_reason` | Of a lost lead. Blank lands `Not given (imported)` with a `defaulted` note. |
| `next_follow_up` | `YYYY-MM-DD` (10:00 India time) or `YYYY-MM-DD HH:MM`. Becomes one reminder for the owner; a lost lead takes none. |
| `notes` | Becomes one note on the lead, at most 2000 characters. |
| `owner_mobile`, `owner_email` | The owner by the mobile or sign-in email of their membership, never by name. |

A value that cannot be kept (a bad pincode, an unknown order value) is left out with a note and the lead lands
incomplete; only the key, the name, an unknown stage or temperature, and a phone clash hold a row in the Import inbox.
