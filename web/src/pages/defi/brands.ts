// Local marks from @web3icons/core 4.0.62 (MIT, see icons/LICENCE).
import type { DeFiAsset, DeFiProtocol } from "@/api/heyapi/types.gen";
import uni from "./icons/uniswap.svg";
import aave from "./icons/AAVE.svg";
import curve from "./icons/CRV.svg";
import lido from "./icons/LDO.svg";
import eth from "./icons/ETH.svg";
import usdc from "./icons/USDC.svg";
import usdt from "./icons/USDT.svg";
import dai from "./icons/DAI.svg";

export const protocols: Record<DeFiProtocol, { name: string; icon: string }> = {
  "uniswap-v2": { name: "Uniswap V2", icon: uni },
  "uniswap-v3": { name: "Uniswap V3", icon: uni },
  "uniswap-v4": { name: "Uniswap V4", icon: uni },
  "aave-v3": { name: "Aave V3", icon: aave },
  curve: { name: "Curve", icon: curve },
  lido: { name: "Lido", icon: lido },
};

// Symbols are untrusted and non-unique. Never assign a brand from the symbol.
const mainnet: Record<string, string> = {
  "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2": eth,
  "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48": usdc,
  "0xdac17f958d2ee523a2206206994597c13d831ec7": usdt,
  "0x6b175474e89094c44da98b954eedeac495271d0f": dai,
  "0xae7ab96520de3a18e5e111b5eaab095312d7fe84": lido,
  "0x7f39c581f595b53c5cb19bd0b3f8da6c935e2ca0": lido,
};
export function assetIcon(asset: DeFiAsset, chain?: string) {
  if (chain !== "1") return undefined;
  return asset.kind === "native" ? eth : mainnet[asset.address?.toLowerCase() ?? ""];
}
