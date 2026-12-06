// SPDX-License-Identifier: Apache-2.0
pragma solidity ^0.8.20;

interface IERC20 {
    function balanceOf(address account) external view returns (uint256);
    function transfer(address to, uint256 amount) external returns (bool);
}

/// @title Forwarder
/// @notice Counterfactual per-deposit-address contract. It holds no privileged
///         state: the token and the collector are immutables baked into its
///         creation code, so only the factory that derives the address can ever
///         deploy it. Anyone may call `sweep`; the funds can only go to the
///         collector fixed at deploy time.
contract Forwarder {
    address public immutable token;
    address public immutable collector;

    constructor(address token_, address collector_) {
        require(token_ != address(0), "token required");
        require(collector_ != address(0), "collector required");
        token = token_;
        collector = collector_;
    }

    /// @notice Moves the full token balance to the immutable collector.
    /// @dev Callable by anyone; destination is fixed, so this is safe and means
    ///      a stuck sweep never requires a specific key.
    function sweep() external returns (uint256 amount) {
        amount = IERC20(token).balanceOf(address(this));
        require(amount > 0, "nothing to sweep");
        require(IERC20(token).transfer(collector, amount), "transfer failed");
    }
}
