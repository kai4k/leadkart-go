-- Inventory: the product_category column comment said the category "drives the default GST
-- percentage". It does not any more: a product takes the rate of the company GST rate entry it
-- names (gst_rate_id; migration 20261123000003 and ADR 0070), and the product-categories list no
-- longer carries a default rate. Comment only; no data and no constraint changes.

-- +goose Up
-- +goose StatementBegin

COMMENT ON COLUMN inventory.products.product_category IS
    'Catalogue category (BRD §6.5): groups products on the product form and matches lead ProductRanges for catalogue browsing. Carries no GST rate: a product takes the rate of its chosen company GST rate entry (gst_rate_id).';

COMMENT ON TABLE shared.product_category_gst_defaults IS
    'Reference data from BRD Appendix C.5: a suggested GST rate (basis points) per ProductCategory. NOT applied to a product: the rate is the company GST rate entry the product names. Read-only for tenants; SuperAdmin write endpoint TODO.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

COMMENT ON COLUMN inventory.products.product_category IS
    'Drives the default GST percentage via shared.product_category_gst_defaults; also matches lead ProductRanges for catalogue browsing (BRD §6.5 + Appendix C.5).';

COMMENT ON TABLE shared.product_category_gst_defaults IS
    'Default GST rate (basis points) per ProductCategory. BRD Appendix C.5 seed. Read-only for tenants; SuperAdmin write endpoint TODO.';

-- +goose StatementEnd
