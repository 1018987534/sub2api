# Unified cyclic account rotation

For all customer inference platforms and protocols, a retryable failure before
semantic output returns to the common account selector after ONE dispatch.

- Two eligible accounts: A B A B A B; one eligible account: A A A A A A.
- Exhausting a round resets only completed retryable failures. The last account
  stays excluded until another eligible account is tried, or a second selection
  confirms that no alternative exists. The existing selector still owns ranking.
- The outer request's total retry/switch budget remains finite. Selection-only
  passes do not consume upstream attempts or create an unlimited retry loop.
- In-flight owner reservations, policy/profit vetoes, missing/revoked credentials,
  incompatible capabilities, real cooldowns, disabled accounts and user exclusions
  are NOT released by a new round. Never clear shared Redis or relax eligibility.
- CachedContent remains bound to its owner: the same selector can reuse only that
  account. Pinned continuation and media lookup ownership also remain intact.
- Client cancellation, content-policy refusals, invalid client input and responses
  after semantic/tool/image output keep their existing no-transparent-replay rules.
- Gemini's configured same-account retry count is moved into its outer request
  budget, with the existing switch count as a lower bound. It is no longer an
  in-service run of repeated calls before trying the next account.

AccountRetryCycle is shared by HTTP, WebSocket, images/media, embeddings, model
discovery, Live creation, voice/realtime, count_tokens, explicit-cache creation and search handlers. Customer API-key authentication
marks inference contexts with WithAccountRotation; Gemini, Anthropic/Bedrock,
Antigravity and HTTP-to-WebSocket forwarding then return failures to selection
instead of hiding generic retry loops inside one credential. Explicit fixed-account
administrator diagnostics retain their own bounded diagnostic contract. Protocol
payload repair remains separate from generic transport/service retries.

Tests pin A/B and single-account sequences, actual protocol-handler dispatches,
finite budgets, pinned caches, cancellation, pre/post-output boundaries, policy
vetoes and owner-reservation isolation. Upstream availability is not guaranteed by
rotation; if every eligible account keeps failing, the final error is returned.
