# Etherscan V2 source verification

`/v2/api` supports the Forge and Hardhat 3 source verification workflows.
Use the [native developer API](api.md#developer-reads) for general reads
and [native proxy verification](verification.md#submission-matching-and-derived-verification)
for proxy bindings. The [original action inventory](p81/product-scope.md#disposition-of-36-v2-actions)
records the disposition of all 36 actions, including aliases.

## Common request contract

Send the configured decimal `chainid`, `module=contract` and one `action`.
Use a query string or a bounded URL-encoded POST form. Supply each selector
and parameter once across both sources. Addresses are 20-byte hex with a
`0x` prefix. Unsupported modules and actions return `status="0"` and
`message="NOTOK"` before backend dispatch or credit reservation.

| Action              | Methods   | Additional input                                               | Success result                         | Credit weight |
| ------------------- | --------- | -------------------------------------------------------------- | -------------------------------------- | ------------- |
| `getabi`            | GET, POST | `address`                                                      | ABI JSON encoded as a string           | 1             |
| `getsourcecode`     | GET, POST | `address`                                                      | One verified source record in an array | 5             |
| `verifysourcecode`  | POST      | `contractaddress` and [source form](#source-verification-form) | Durable job GUID                       | Free          |
| `checkverifystatus` | GET, POST | `guid`                                                         | `Pass - Verified`                      | Free          |

Both job actions require an authenticated key with `contract:verify`.
With prepaid billing enabled, use a key with **both** `api:read` and
`contract:verify` for the full tool workflow. Priced preflights require
`api:read` and accept only the common selectors and address after key
removal. They share the [native prices and quota](billing.md#prepaid-credit-and-top-up-identity).
Operator keys remain subject to quota and spend no user credit.
With billing disabled, anonymous preflight is available. A supplied key
must have `api:read` or `contract:verify`. Payment headers are rejected.

## Source verification preflight

Forge checks `getabi` and Hardhat 3 checks `getsourcecode` before submitting
a verification job. Both use the writer and the same current deployment
resolver as native reads. Only an exact address result satisfies preflight.
A prior deployment at the same address, a source with identical code or a
proxy's verified implementation cannot verify the requested deployment.
When the code is known but the required proof is missing, the response is
`status="0"`, `message="NOTOK"`, `result="Contract source code not verified"`.
Missing current code evidence reports unavailable.

For priced user keys, a successful `getabi` costs one base unit and
`getsourcecode` costs five. An unverified result releases the reservation.
Submission and status checks have no credit charge.

For a verified proxy, `getabi` returns the proxy's own ABI. The source
read checks the binding in the same snapshot and reports `Proxy` and
`Implementation` only for a current binding. A clone with no verified
source of its own still fails preflight.

## Source-Verification Form

`contract.verifysourcecode` requires exactly one value for every supplied
parameter and rejects unknown parameters. In addition to the common selectors
and `contractaddress`, these fields are accepted:

| Parameter                                        | Rule                                                                                                                                                                                                                                                     |
| ------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `sourceCode`                                     | Required, non-empty, and within the configured verification input limit. It is plain source for `solidity-single-file` and an inline-source Standard JSON object for the JSON formats. Duplicate JSON keys and external source URLs are rejected.        |
| `codeformat`                                     | Required: `solidity-single-file`, `solidity-standard-json-input`, or `vyper-json`. Vyper accepts application-supported versions, with an exact `contractname` target file and inline sources/interfaces; per-version capabilities govern settings.       |
| `contractname`                                   | Required. It is only a same-quality candidate hint: a single Solidity file may use a bare contract name and Standard JSON uses `source:name`. It can never make a weaker match win.                                                                      |
| `compilerversion`                                | Required and normalized at submission. Solidity availability is resolved asynchronously: unsupported versions fail the job; temporary catalog failures are retryable. Vyper versions must pass the application-supported capability check at submission. |
| `optimizationUsed`                               | Optional `0` or `1`; it must not conflict with Standard JSON settings.                                                                                                                                                                                   |
| `runs`                                           | Optional canonical integer `0..1000000`, Solidity only; it must not conflict with Standard JSON settings.                                                                                                                                                |
| `constructorArguments` / `constructorArguements` | Accepted for wire compatibility when it is valid even-length hexadecimal. Verifier v2 ignores the value and instead discovers, ABI-decodes, and re-encodes constructor arguments from canonical creation input.                                          |
| `evmVersion` / `evmversion`                      | Optional compiler EVM version; `default` means omitted. Both spellings are accepted only when they do not conflict.                                                                                                                                      |
| `licenseType`                                    | Optional canonical integer `1..14` with default `1`. Accepted as a compatibility hint and omitted from verifier jobs.                                                                                                                                    |
| `libraryname1..10`, `libraryaddress1..10`        | Optional paired Solidity library bindings. Multi-file names are source-qualified and every address is validated.                                                                                                                                         |

The server replaces caller output selection with the bounded exact-target
artifact set, derives chain/address/code hash/block hash/runtime bytecode and
creation input from canonical PostgreSQL facts, and never grants Sourcify
upload consent through this compatibility form. The returned GUID is the
durable local verification-job UUID.

### Hardhat 3

Hardhat 3 projects use `@nomicfoundation/hardhat-verify` 3.x and point the
chain descriptor's Etherscan API URL at the exact `/v2/api` boundary. Keep the
API key in a Hardhat configuration variable or keystore rather than committing
it to the project:

```ts
import hardhatVerify from "@nomicfoundation/hardhat-verify";
import { configVariable, defineConfig } from "hardhat/config";

export default defineConfig({
  plugins: [hardhatVerify],
  verify: {
    etherscan: {
      apiKey: configVariable("ETHERVIEW_API_KEY"),
    },
  },
  chainDescriptors: {
    123456: {
      name: "ExampleChain",
      blockExplorers: {
        etherscan: {
          name: "Etherview",
          url: "https://explorer.example.invalid",
          apiUrl: "https://explorer.example.invalid/v2/api",
        },
      },
    },
  },
});
```

Run the Etherscan provider explicitly:

```sh
npx hardhat verify etherscan --network example \
  0x1234567890123456789012345678901234567890
```

The provider checks existing source with `GET`, submits Standard JSON with
`POST`, and polls the returned GUID with `GET`. Running `hardhat verify`
without the `etherscan` subtask also invokes Blockscout and Sourcify; that
multi-provider behavior is outside this compatibility contract. Hardhat 2
configuration and request behavior are not supported.

### Foundry

Foundry can use the same strict compatibility boundary through its
custom Etherscan-compatible verifier. Keep the API key only in the
`VERIFIER_API_KEY` process environment and include the mandatory deployment
chain in both the API URL and Forge chain selector:

```sh
VERIFIER_API_KEY="$ETHERVIEW_API_KEY" forge verify-contract \
  --verifier custom \
  --verifier-url 'https://explorer.example.invalid/v2/api?chainid=1' \
  --chain 1 \
  --watch \
  --constructor-args 000000000000000000000000000000000000000000000000000000000000002a \
  0x1234567890123456789012345678901234567890 \
  src/Example.sol:Example
```

Without `--flatten`, Forge checks the existing ABI with `GET`, submits the
Standard JSON form with `POST`, and polls `checkverifystatus` with `POST` when
`--watch` is present. The URL query keeps `chainid` on every request; `--chain`
also selects Forge's chain behavior and does not replace the required API
parameter. Repeating the command after publication returns Forge's
already-verified short circuit and does not create another durable job.
Constructor arguments remain compatibility hints at submission: Etherview
still derives and persists the exact value from canonical creation input.

## API-Key and Error Boundary

- `/v2/api` accepts a key through `X-API-Key`, the `apikey` query parameter,
  or, for URL-encoded `POST`, the bounded `apikey` form field. Use one source. A matching
  header and parameter are accepted. Conflicting sources, repeated keys
  or a parameter in both the query and form are rejected. The adapter
  removes the key before forwarding parameters to the verifier.
- Success returns `{ "status": "1", "message": "OK", "result": ... }`.
  Ordinary validation and lookup failures keep HTTP 200 and return
  `status="0"` with `message="NOTOK"`. Authentication, malformed requests,
  size limits, unavailable billing, rate limits and unexpected backend
  failures can use HTTP error statuses with the same envelope.
- Equivalent submissions reuse the durable GUID. Queue capacity failures
  set `Retry-After: 30` and use HTTP 429 for a user or 503 for global
  saturation. Polling a queued or running job returns `Pending in queue`.
  Compilation, matching and terminal job failures return
  `Fail - Unable to verify`. A missing job or a proxy GUID returns
  `Unable to locate verification request`.

## Proxy verification

Submit `POST /api/v1/contracts/{address}/proxy/verification` with the
optional expected implementation and poll `GET /api/v1/verifier/jobs/{id}`.
This endpoint also accepts historical proxy GUIDs. A successful outcome
identifies the mapping at publication. Read the current binding separately
after an upgrade. Neither proxy extension is available on `/v2/api`.
