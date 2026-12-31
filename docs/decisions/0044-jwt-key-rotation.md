# 0044 — JWT key rotation: a `kid` in every token and a verifying keyset

Status: **accepted** (2026-12-31; proposed the same day) — not built yet. The owner's answers to the open points are
in *Decided* at the end.

## Context
Tokens are ES256, signed by one private key (`EC_PRIVATE_KEY_PATH`) and verified with its one public key
(`EC_PUBLIC_KEY_PATH`). A strong algorithm doesn't make a key last forever: a key can leak (a backup, a laptop, a
person who leaves with access to the server), and today swapping it means every live token stops verifying at the
same moment — every user is signed out, mid-request. There is no way to roll a key over gently.

## Proposal
1. **Every token carries a `kid` header**: the key's id, derived from its public key (the first 16 hex characters of
   the SHA-256 of its DER encoding — RFC 7638's idea, no configuration to keep in step). The verifier picks the key
   by `kid`, never tries keys one after another.
2. **One signing key, a keyset for verifying.** The current private key signs; verification accepts the current
   public key plus the previous ones listed in a new optional `EC_PUBLIC_KEY_PATHS_PREVIOUS` (comma-separated
   paths). A `kid` that is in neither is a 401 `unauthorized`, like a bad signature. A token without a `kid` (issued
   before this change) is checked against the current key only, and only while that key is still the one from
   before this change: the first rotation ends it (*Decided*).
3. **A planned rotation signs nobody out.** Generate the new pair; deploy it as the current key with the old public
   key under `…_PREVIOUS`; live access tokens (15 min) and refresh tokens keep verifying, and every refresh re-signs
   with the new key. After `REFRESH_TOKEN_DURATION` (168h) every live refresh token is a new one; drop the old public
   key in the next deploy.
4. **A suspected leak rotates without a previous key**: the new pair alone, so every token signed with the leaked
   key stops at once (everyone signs in again) — the price of a leak, on purpose.
5. **When**: at once on a suspected leak or when someone with access to the private key leaves; else once a year
   (runbook, with the key files' owner and mode of decision 0022 item 7 on the new files).
6. **No JWKS endpoint** in the boilerplate: only the service itself verifies its tokens. A service whose tokens
   other services verify serves its keyset as JWKS (`/.well-known/jwks.json`, public keys only, each with its `kid`)
   from the same list.

## Why
The rotation itself is cheap (a pair of files); what makes it rare and risky is that it signs everyone out. With
a `kid` and a short list of previous keys, a rotation becomes a routine deploy, so it can actually happen on
schedule and after a departure, and a leak still has its hard stop.

## Decided (owner, 2026-12-31)
- **When:** once a year on a schedule, **and** at once when someone with access to the private key leaves, **and**
  at once on a suspected leak (the leak case without a previous key, item 4).
- **Previous keys:** a list of paths, `EC_PUBLIC_KEY_PATHS_PREVIOUS` (comma-separated), not a folder: what is
  accepted is exactly what is written, and dropping a key is an env change plus a deploy; a stray file can't be
  accepted by accident.
- **A token without a `kid`:** accepted only while the current key is the pre-change key, checked against it alone;
  the first rotation refuses them (no date to keep in config).
