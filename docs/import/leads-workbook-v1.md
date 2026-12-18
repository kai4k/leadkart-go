# Leads workbook v1

The company's leads, as a spreadsheet the importer reads and sends to `POST /api/v1/crm/leads/bulk` in chunks
(1 to 500 rows). It is a second workbook beside `workbook-v1.md`: one sheet per kind, one (sheet, kind) one
import. Every value is a string; Go parses it. Gate `crm.leads.import`.

## Sheet Leads (kind `leads`)

| Column | Meaning |
|---|---|
| `source_key` | The exporter's stable key of the lead, at most 200 characters; required. A lead key is its own key space: a customer with the same key does not make it `already_there`. |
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

## Sheet Follow-ups (kind `lead_follow_ups`)

The calls already made on a lead, sent to `POST /api/v1/crm/follow-ups/bulk`. Send the Leads sheet first; a call whose lead has not landed waits in the Import inbox (`waiting_for`) and lands on a retry.

| Column | Meaning |
|---|---|
| `source_key` | The exporter's stable key of the call; required; one call is one key. |
| `lead_key` | The `source_key` of the lead the call is on, from the Leads sheet; required on every call (a call without one is `to_fix`, `required`). It names a lead only: a customer with the same key is not that lead. |
| `date` | `YYYY-MM-DD` (10:00 India time; today is allowed), `YYYY-MM-DD HH:MM` (India time) or RFC 3339; required, never in the future. |
| `outcome` | connected, no answer, busy, wrong number, not interested, interested, callback requested, converted or other (case, spaces and underscores do not matter). Blank lands as other; an unknown label lands as other with a `mapped_to_other` note. |
| `notes` | The call's notes, at most 4000 bytes. |
| `by_mobile`, `by_email`, `by_name` | The member who called, by mobile or sign-in email, never by name; the name is kept when nobody matches. With none of them, or no match, the call is filed under the lead's current owner, else the lead's creator, else the importer. |

A staff import (no importing member) of a lead whose owner is not a member yet keeps the row's `notes` and `next_follow_up` on the lead and answers the row note `next_step_waiting_for_owner`; the owner files the note and gets the reminder when the lead is given to them.
