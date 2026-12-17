# Native balance Mainnet samples

On 2026-12-17 the independent reference client used JSON-RPC over HTTPS with
Python and curl. The public dRPC gateway reported `Geth/v10.0.0/drpc`. This
identifies the gateway, not a pinned execution binary. The network returned
chain ID `1` and Genesis hash
`0xd4e56740f876aef8c010b86a40d5f56745a118d0906a34e69aec8c0db1cb8fa3`.

The client read canonical headers, selected the addresses below and called
`eth_getBalance` with `blockHash` and `requireCanonical=true`. For transaction
evidence it checked the length and ordered transaction hashes of
`debug_traceBlockByHash` with `prestateTracer` in diff mode. All values below
are decimal Wei unless labeled Gwei. Reads of preceding blocks were made
solely for the independent comparisons. The indexer never needs them.

## Block identities

| Height   | Hash                                                                 | Purpose                     |
| -------- | -------------------------------------------------------------------- | --------------------------- |
| 1004     | `0x3aa173397b610df7f96ad29f76a3868890b5d6ac09fdf139bd5a7a57360f89c2` | Reward reference            |
| 1005     | `0x2ea79610a03aac625168b914446b9d069b48985a1a43a5d9b1d4f034a5b26d4b` | Miner and uncle             |
| 1009     | `0x80b2105c40a693d5dbd4b23fbe5ae02dbbd4c19c5e905b7205e9ae262fd424b6` | Overlap reference           |
| 1010     | `0x1c0e469dea30b15ac9eb59e3eca5dd590eb57c33dfdbcd17856242907ad6a673` | Miner also paid for uncle   |
| 1919999  | `0xa218e2c611f21232d857e3c8cecdcdf1f65f25a4477f98f6f47e4063807f2308` | DAO membership              |
| 1920000  | `0x4985f5ca3d2afbec36529aa96f74de3cc10a2a4a6c44f2157a57d2c6059a11bb` | DAO transition              |
| 15537393 | `0x55b11b918355b1ef9c5db810302ebad0bf2544255b530cdce90674d5887bb286` | Last PoW block              |
| 15537394 | `0x56a9bb0302da44b8c0b3df540781424684c3af04d0b7a38d72842b762076a664` | First PoS block             |
| 17034870 | `0xe22c56f211f03baadcc91e4eb9a24344e6848c5df4473988f893b58223f5216c` | Shanghai, empty withdrawals |
| 17034871 | `0x17cf53189035bbae5bce5c844355badd701aa9d2dd4b4f5ab1f9f0e8dd9fea5b` | First three withdrawals     |

## PoW and DAO

Block 1005 had zero transactions. Its single uncle at height 1003 had hash
`0xe7aceb75ca8dd6bbccd67708bdc8f971ea07a818df294146a97c89ef2fdfa64c`.
Both exact results matched the expected rewards. The [PoW fixture](../../internal/integration/testdata/mainnet-pow-1005.json)
includes the authenticated block and uncle headers and the two end values.

| Beneficiary                                  |                At 1004 |                At 1005 |              Credit |
| -------------------------------------------- | ---------------------: | ---------------------: | ------------------: |
| `0xbb7b8287f3f0a933474a79eae42cbca977791171` | 2224062500000000000000 | 2229218750000000000000 | 5156250000000000000 |
| `0x1b7047b4338acf65be94c1a3e8c5c9338ad7d67c` |  575312500000000000000 |  579062500000000000000 | 3750000000000000000 |

In the [overlapping beneficiary fixture](../../internal/integration/testdata/mainnet-pow-1010.json)
the miner and the beneficiary of the uncle at height 1008 are both
`0xbb7b8287f3f0a933474a79eae42cbca977791171`. The independent exact
balance rose from 2239375000000000000000 Wei at 1009 to
2248281250000000000000 Wei at 1010. `TestNativeBalanceOverlappingPoWRewards`
checks one exact input and one published member. A competing RPC observation
after acquisition instead yields quarantine and no effective publication.

For [EIP-779](https://eips.ethereum.org/EIPS/eip-779), the sample included every
address in go-ethereum v1.17.11 `params.DAODrainList()` and the refund contract
`0xbf4ed7b27f1d666546e30d74d50d173d20bca754`. Of 116 drain addresses, 64 held
funds in the [pre-fork allocation](../../internal/enrich/dao_fork_balances.json)
and 52 held zero. At the fork all 116 held zero and the refund contract rose
from zero to exactly the sum of the debits, 12001961845205763407115004.
The resulting transition contains 65 changed addresses.

## Merge and Shanghai

The client sampled the beneficiary of each block. The last PoW block's
beneficiary gained another 2 ETH after transactions. The other three
transaction balances matched the exact block-end values.

| Height   | Beneficiary                                  | Last transaction post-balance |      Block-end balance |
| -------- | -------------------------------------------- | ----------------------------: | ---------------------: |
| 15537393 | `0x829bd824b016326a401d083b33d092293333a830` |        1167072334587521068859 | 1169072334587521068859 |
| 15537394 | `0xeee27662c2b8eba3cd936a23f039f3189633e4c8` |          45324752849850680414 |   45324752849850680414 |
| 17034870 | `0x388c818ca8b9251b393131c08a736a67ccb19297` |          78246385263241907171 |   78246385263241907171 |
| 17034871 | `0x0b70b578abd96aab5e80d24d1f3c28dbde14356a` |           2347861406624715091 |    2347861406624715091 |

No recipient below had a transaction balance change in block 17034871.
All three exact results matched the prior value plus the withdrawal converted
from Gwei to Wei.

| Recipient                                    |        At 17034870 |       Gwei |         At 17034871 |
| -------------------------------------------- | -----------------: | ---------: | ------------------: |
| `0x6193f68d97921f4765d72a3e6964fc990c59e0e5` | 689782801655717295 | 4451500756 | 5141283557655717295 |
| `0x9d213de20afd12c56075137bcb68d0d386122a0c` |                  0 | 4547643423 | 4547643423000000000 |
| `0xcfc7e96be27d836b034b37132052549611341108` |     20443633854000 | 4440880509 | 4440900952633854000 |

## Independent acceptance rerun

On 2026-12-17 from 02:47 to 02:51 UTC, Python 3.15.3 and curl 8.14.1
queried the [public dRPC endpoint](https://drpc.org/docs/ethereum-api)
at `https://eth.drpc.org/`. The chain ID, Genesis hash and gateway version
matched the original sample. All ten canonical block hashes and both uncle
headers matched. The client checked all 250 block-hash balance reads across
126 distinct addresses, with zero mismatches.

| Sample                   | Exact balances | Ordered transaction traces |
| ------------------------ | -------------: | -------------------------: |
| PoW rewards with uncles  |              6 |                          0 |
| DAO drain and refund     |            234 |                          4 |
| Last PoW and first PoS   |              2 |                     1 + 80 |
| Shanghai and withdrawals |              8 |                  184 + 267 |
| Total                    |            250 |                        536 |

The 536 trace results matched the canonical transaction hashes in order.
The four transactions at the DAO fork changed none of the 117 sampled
balances. All four Merge and Shanghai beneficiary post-balances matched
the values above. None of the three withdrawal recipients appeared in a
transaction balance change.

The SHA-256 of the exact balances was
`a948d4e6d1aaa1f7c4c83970bb9a5c0712baff0d75dfa29233643cc9e24c09a9`.
To reproduce it, sort by numeric height then lowercase address and write
one UTF-8 row per balance as `height<TAB>block_hash<TAB>address<TAB>wei<LF>`.
Use decimal height and Wei, lowercase `0x`-prefixed hashes and addresses,
and no header.

## Verification scope

`TestNativeBalanceProtocolExactInputs` replays the real PoW sample through
Sync and the PostgreSQL publisher. `TestNativeBalanceMainnetDAO` checks
membership and the independent refund amount. The Merge and Shanghai
comparisons above are external reference calculations. All samples trust
the archival RPC for returned values. They establish neither full Mainnet
coverage nor the two production layouts' [offline acceptance](../plans/P30-contract-verification.md#offline-balance-acceptance).
