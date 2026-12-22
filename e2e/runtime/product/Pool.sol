// SPDX-License-Identifier: MIT
pragma solidity =0.8.30;

// A reviewed LP with one owner. The balances stay fixed across forks while
// the reserve observed by each new DeFi publication changes.
contract Pool {
    event Transfer(address indexed from, address indexed to, uint256 amount);

    address public constant factory = address(0x1111);
    address public constant token0 = address(0x3333);
    address public constant token1 = address(0x4444);
    uint256 public constant totalSupply = 1;
    uint112 private reserve;

    function balanceOf(address holder) external pure returns (uint256) {
        return holder == address(0x5555) ? 1 : 0;
    }

    function update(uint112 next) external {
        if (reserve == 0) emit Transfer(address(0), address(0x5555), 1);
        reserve = next;
    }

    function getReserves() external view returns (uint112, uint112, uint32) {
        return (reserve, 42, 0);
    }
}

contract PoolFactory {
    function allPairsLength() external pure returns (uint256) {
        return 1;
    }

    function allPairs(uint256) external pure returns (address) {
        return address(0x2222);
    }

    function getPair(address, address) external pure returns (address) {
        return address(0x2222);
    }
}
