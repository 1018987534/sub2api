# Upstream per-image cost

The account create/edit form exposes **Upstream image cost**. The administrator
sets each upstream model's 1K/2K/4K USD base prices and an independent multiplier.
Use an exact upstream model ID or `*` as the account default; exact models take
priority. All four numbers are required, finite and non-negative. Zero is an
explicit free price/rate, not an absent setting. Remove all rules to use the
existing cost pipeline.

The API stores rules in `accounts.extra.image_cost_pricing`:

```json
{
  "image_cost_pricing": [
    {
      "model": "gpt-image-2",
      "price_1k": 1,
      "price_2k": 2,
      "price_4k": 4,
      "rate_multiplier": 0.004
    }
  ]
}
```

These numbers are an example, not a supplier price declaration. For a supplier
charging a fixed net USD amount per image, enter that amount as the base price
and use multiplier 1. Prices must use the same USD unit as the application's
cost accounting; apply currency/credit conversion before entering them. The
account's upstream payment fee is added once, so do not include it a second
time in the base price or image multiplier.

Publishing this feature does not populate any account's image prices. An empty
`image_cost_pricing` deliberately keeps the legacy formula, including a token
multiplier applied to the customer image base price. For example, a customer
price of $0.005 and an effective token rate of 0.004072 still produce
$0.00002036 until an independent image rule is configured. A confirmed net
cost of $0.004 per image uses base price 0.004 and image multiplier 1; an
existing 1.8% payment fee then produces $0.004072 per successful image. Use
equal size-tier prices only when the supplier charges the same amount for
those tiers.

## Calculation and precedence

`applyAccountImageCost` applies only to successful per-image/per-request image
usage; token-priced images and video keep their existing rules. It runs after
the channel/account statistics pricing pipeline, so an explicit account image
rule takes priority. Without a matching image rule the existing pipeline is
unchanged. Upstream token-rate probes never write `image_cost_pricing`.

- Customer debit continues to use the existing customer/group prices and rates.
- Upstream base = sum of successful images × their upstream size-tier prices.
- Effective image rate = configured image multiplier × (1 + payment fee / 100).
- Cost = upstream base × effective image rate.

The resolver uses the final upstream model first, then the billing/requested
model when necessary. Recognized size-breakdown counts are bounded by the
successful image count; remaining images use the resolved request size. Cache
token counters in the breakdown are excluded. Missing/automatic sizes follow
the existing 2K default.

Usage logs store upstream base in `account_stats_cost` and the fee-adjusted
image rate in `account_rate_multiplier`. Existing statistics, exports and usage
details therefore share the same cost formula. Normal gateway account quota
accounting uses the same base and rate. The admin tooltip shows upstream base
and the effective rate, with sufficient precision to reproduce the cost.

Batch submission stores an independent `{unit_price, rate_multiplier}` snapshot
in `batch_image_jobs.account_image_cost`. Settlement multiplies it only by the
successful image count. Later configuration edits do not reprice submitted
jobs, retries do not repeat the customer debit, and legacy batch jobs retain
their original behavior. Existing customer batch price/discount/hold semantics
are unchanged.

## Migration and release

Migration `258_account_image_cost_pricing.sql` adds the nullable batch snapshot
and removes the numeric precision/scale constraint from account-rate snapshots
so a rate such as `0.004072` survives persistence. Migration 260 applies the
same unconstrained `NUMERIC` type to environments that executed the original
258 with `numeric(20,12)`. Both preserve stored historical values.

Removing this constraint is a metadata change; increasing the scale would
rewrite the usage table. The current migrations use a 5-second lock timeout
and a 30-second statement timeout. Check the actual pending SQL and locks
before release. An old application can read the unconstrained column;
application rollback does not shrink the schema or remove already-recorded
snapshots. No production data repair is part of the application migration.

Apply only verified supplier image prices when enabling the feature. Historical
cost corrections require the rules that applied at the time and a separate
reviewable difference report; do not recalculate historical customer debits.

After enabling a price, read the account back through the admin API and check
a new successful image request through `/api/v1/admin/usage`. Its
`account_stats_cost` must contain the upstream image base, and that base times
`account_rate_multiplier` must match the confirmed cost and existing payment
fee. Also check the stored usage row and the unchanged customer debit. A
deployed version, saved setting or old usage row alone does not establish that
new billing is correct. Old rows remain snapshots until a separately reviewed
historical correction is authorized.

## Verification

Focused service tests cover customer-price independence, size tiers, mixed
outputs, zero/missing values, token-image compatibility, payment fees, CRUD
validation, quota accounting, batch snapshots and retry idempotency. Frontend
tests cover create/edit persistence, incomplete-rule rejection and previews.

The optional repository test `TestAccountImageCostStorage` uses
`SUB2API_IMAGE_COST_TEST_DSN` pointing to a disposable local PostgreSQL database.
It runs schema changes, cost aggregation and batch repository round trips in a
transaction-local schema and rolls back its DDL and test records.
