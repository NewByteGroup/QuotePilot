# Carrier offer search wire contract

Issue #73 closes the S3a transport decision in ADR-004. Core already sends POST /v1/carrier-offers/search. The engine returns normalized per-equipment charges with positive plain decimal strings and no currency conversion. A null offer is a successful search with no usable result; provider failures must not be represented as no offer. Core owns LIVE/MIRROR and keeps its current checkpoint and validation.

CMA CGM is the first adapter. Use the carrier's validityTo date and no synthesized TTL; the adapter treats the day as inclusive in UTC. Do not use alternate routes, duplicate included charges or apportion BL fees. The contract cannot represent per-BL or unquantified charges; an offer requiring them is not usable.

Live wiring is not approved in this slice. The S3a request does not contain the net weight per container required by SpotOn, and Core's LIVE binding cannot label a synthetic response. The production app must return a configuration error without a provider; use injected providers only for HTTP tests. A live follow-up must verify real SpotOn charge and pricing coverage, define the source of net weight, and verify account-specific request requirements.
