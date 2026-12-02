# Fixed-image account cost from the synced upstream rate

For a dedicated image request that actually uses fixed-image group billing,
account cost is successful billable image count multiplied by the existing
effective account rate. No upstream image quote or manual image-price table
is required. This is the user-confirmed rule of December 2, 2026.

## Formula

    account rate R = upstream declared base multiplier U × local conversion ratio C
    effective rate E = R × (1 + upstream payment fee percent / 100)
    account cost = successful billable image count N × E

The upstream billing probe already persists R. Image billing consumes that rate
through Account.BillingRateMultiplier(); it does not multiply U or C a second
time. A zero account rate remains an explicit zero. With U=1, C=0.004, N=1 and
a 1.8% payment fee, the cost is 0.004072 USD. Two images cost 0.008144 USD.
The same rate applies to 1K, 2K and 4K. Customer sale prices do not enter this
account-cost formula.

## Activation and boundaries

Both usage gateways mark the actual successful pricing branch on CostBreakdown.
This avoids reconstructing pricing later from a stale group or a model name.
The mark is set when the quote uses a configured group image-size price, a
per-request/image group model price, or the dedicated-image force-count switch.
A group can use its configured fixed image price with that switch disabled;
this is the production group 85 case.

The account override also requires a dedicated image endpoint, a positive
successful image count, no video, and a final image/per_request billing mode.
Token quotes, mixed Responses/Chat/WS requests, video and nonfixed groups retain
their existing account costs. Default/channel image prices alone do not opt in.
The customer pricing calculation and its existing multipliers are unchanged.

## Storage, quotas and batch jobs

For matching new usage, account_stats_cost stores N and account_rate_multiplier
stores E. Account quotas use the same N × E as statistics, admin views and
exports. Existing readers continue to use the stored base multiplied by the
stored effective rate. The historical total_cost and customer actual_cost keep
their established meanings.

New fixed-image group batches save a cost snapshot with unit_price=1 and
rate_multiplier=E at submission. Settlement uses successful images only and
keeps the original quote if sync or fees change while a job is running.
Retry idempotency is unchanged. Legacy snapshots and jobs without a snapshot
keep their previous settlement interpretation.

The obsolete accounts.extra.image_cost_pricing UI, parser and override are
removed. Existing obsolete JSON is ignored by the cost calculation. Remove the
previous temporary production override for account 12493 after deploying the
new code and read back the account, preserving other settings.

## Release and acceptance

No new database migration or historical cost rewrite is required. Keep applied
migrations 258/259/260 and their checksum compatibility rules unchanged; the
existing nullable batch snapshot and account-rate precision remain in use.

Publish the same complete commit verified on cdy/main through the single OVH
control release tool. Verify the process/artifact hash, ready status, unchanged
PostgreSQL/Redis start times, public routes and assets. Use new natural image
traffic after the switch to confirm base=count, rate=0.004072 for account 12493,
and the existing customer charge. Do not replay paid requests or backfill
historical rows without separate authorization.

Regression coverage includes all three image sizes, multiple counts, sale-price
changes, rate changes, zero rates, obsolete rules, group model prices, forced
count billing, Token and mixed exclusions, scheduler hydration, batch quote
freezing, partial success, legacy snapshots and settlement idempotency.
