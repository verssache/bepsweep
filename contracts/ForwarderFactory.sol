// SPDX-License-Identifier: Apache-2.0
pragma solidity ^0.8.20;

import "./Forwarder.sol";

/// @title ForwarderFactory
/// @notice Deploys and sweeps counterfactual Forwarder contracts.
///
/// Security model:
///  - `token` and `collector` are immutable, so the factory can never be
///    repointed at a different token or a different treasury.
///  - `operator` is the only key that can call `deployAndSweep`, which bounds
///    the blast radius of a compromised hot key to "sweep to the fixed
///    collector" (it can never move funds elsewhere).
///  - `operator` is rotatable by `owner` through a two-step, timelocked
///    handover, so a leaked operator key is recoverable without redeploying.
contract ForwarderFactory {
    address public immutable token;
    address public immutable collector;
    address public immutable owner;

    address public operator;
    address public pendingOperator;
    uint256 public operatorChangeTime;

    uint256 public constant OPERATOR_CHANGE_DELAY = 2 days;

    event ForwarderDeployed(bytes32 indexed salt, address indexed forwarder, address indexed token, address collector);
    event ForwarderSwept(bytes32 indexed salt, address indexed forwarder, address indexed token, address collector, uint256 amount);
    event OperatorChangeProposed(address indexed next, uint256 effectiveAt);
    event OperatorChangeCancelled(address indexed previous);
    event OperatorChanged(address indexed previous, address indexed next);

    modifier onlyOperator() {
        require(msg.sender == operator, "not operator");
        _;
    }

    modifier onlyOwner() {
        require(msg.sender == owner, "not owner");
        _;
    }

    constructor(address token_, address collector_, address operator_, address owner_) {
        require(token_ != address(0), "token required");
        require(collector_ != address(0), "collector required");
        require(operator_ != address(0), "operator required");
        require(owner_ != address(0), "owner required");
        token = token_;
        collector = collector_;
        operator = operator_;
        owner = owner_;
    }

    /// @notice Predicts the Forwarder address for a salt.
    function predictAddress(bytes32 salt) public view returns (address predicted) {
        bytes32 hash = keccak256(
            abi.encodePacked(
                bytes1(0xff),
                address(this),
                salt,
                keccak256(abi.encodePacked(type(Forwarder).creationCode, abi.encode(token, collector)))
            )
        );
        predicted = address(uint160(uint256(hash)));
    }

    /// @notice Deploys the Forwarder if needed and sweeps it to the collector.
    /// @dev The sweep amount is read before deployment so the emitted amount is
    ///      exactly what was transferred.
    function deployAndSweep(bytes32 salt) external onlyOperator returns (address forwarder, uint256 amount) {
        forwarder = predictAddress(salt);
        if (forwarder.code.length == 0) {
            forwarder = address(new Forwarder{salt: salt}(token, collector));
            emit ForwarderDeployed(salt, forwarder, token, collector);
        }
        amount = Forwarder(forwarder).sweep();
        emit ForwarderSwept(salt, forwarder, token, collector, amount);
    }

    /// @notice Starts the timelocked, two-step rotation of the operator.
    /// @dev The owner can be a multisig. The new operator must call
    ///      `acceptOperator` after the delay; until then the current operator
    ///      stays in control, so a mistaken proposal is harmless.
    function proposeOperator(address next) external onlyOwner {
        require(next != address(0), "operator required");
        require(next != operator, "already operator");
        pendingOperator = next;
        operatorChangeTime = block.timestamp + OPERATOR_CHANGE_DELAY;
        emit OperatorChangeProposed(next, operatorChangeTime);
    }

    /// @notice Cancels a pending rotation before it is accepted.
    function cancelOperatorChange() external onlyOwner {
        require(pendingOperator != address(0), "no pending change");
        emit OperatorChangeCancelled(pendingOperator);
        pendingOperator = address(0);
        operatorChangeTime = 0;
    }

    /// @notice Completes rotation. The incoming operator must accept, so a
    ///         typo can never lock the contract.
    function acceptOperator() external {
        require(msg.sender == pendingOperator, "not pending operator");
        require(operatorChangeTime != 0 && block.timestamp >= operatorChangeTime, "delay not elapsed");
        address previous = operator;
        operator = pendingOperator;
        pendingOperator = address(0);
        operatorChangeTime = 0;
        emit OperatorChanged(previous, operator);
    }
}
