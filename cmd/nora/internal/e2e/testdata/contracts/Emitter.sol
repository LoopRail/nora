// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

// Stands in for Arc's USDC system emitter: it logs Transfer events from its own
// address, with amounts in 18-decimal precision, independent of any token contract.
contract Emitter {
    event Transfer(address indexed from, address indexed to, uint256 value);

    function fire(address from, address to, uint256 value) external {
        emit Transfer(from, to, value);
    }
}
