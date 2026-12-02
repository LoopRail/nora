// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

// A minimal ERC-20 shaped like USDC (6 decimals) for end-to-end tests.
// It is deliberately plain: the indexer must work against anything that emits the
// standard Transfer event. Deploy it twice to get a "real" and a "fake" token.
contract TestToken {
    string public constant name = "Test USD Coin";
    string public constant symbol = "tUSDC";
    uint8 public constant decimals = 6;

    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;

    event Transfer(address indexed from, address indexed to, uint256 value);
    event Approval(address indexed owner, address indexed spender, uint256 value);

    function mint(address to, uint256 value) external {
        balanceOf[to] += value;
        emit Transfer(address(0), to, value);
    }

    function transfer(address to, uint256 value) external returns (bool) {
        _move(msg.sender, to, value);
        return true;
    }

    function approve(address spender, uint256 value) external returns (bool) {
        allowance[msg.sender][spender] = value;
        emit Approval(msg.sender, spender, value);
        return true;
    }

    function transferFrom(address from, address to, uint256 value) external returns (bool) {
        uint256 allowed = allowance[from][msg.sender];
        require(allowed >= value, "allowance");
        allowance[from][msg.sender] = allowed - value;
        _move(from, to, value);
        return true;
    }

    // Several Transfer logs in ONE transaction: each must be indexed separately.
    function batchTransfer(address[] calldata tos, uint256[] calldata values) external {
        require(tos.length == values.length, "length");
        for (uint256 i = 0; i < tos.length; i++) {
            _move(msg.sender, tos[i], values[i]);
        }
    }

    function _move(address from, address to, uint256 value) internal {
        require(balanceOf[from] >= value, "balance");
        balanceOf[from] -= value;
        balanceOf[to] += value;
        emit Transfer(from, to, value);
    }
}
