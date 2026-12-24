// SPDX-License-Identifier: MIT
pragma solidity =0.8.30;

import "@openzeppelin/contracts/proxy/beacon/BeaconProxy.sol";
import {StorageSlot} from "@openzeppelin/contracts/utils/StorageSlot.sol";
import {ERC1967Utils} from "@openzeppelin/contracts/proxy/ERC1967/ERC1967Utils.sol";
import "@openzeppelin/contracts/proxy/beacon/UpgradeableBeacon.sol";

// A one-wei fee makes each executed facet visible in the transaction
// state diff, including calls that otherwise only emit logs.
abstract contract Fee {
    address payable private immutable recipient = payable(address(this));

    receive() external payable {}

    function charge() internal {
        (bool sent,) = recipient.call{value: 1}("");
        require(sent);
    }
}

contract First is Fee {
    event Recorded(uint256 amount);

    function record() external payable returns (uint256) {
        charge();
        emit Recorded(1);
        return 1;
    }
}

contract Second is Fee {
    event Recorded(bytes32 amount);

    function record() external payable returns (bytes32) {
        charge();
        emit Recorded(bytes32(uint256(2)));
        return bytes32(uint256(2));
    }
}

// No single implementation explains this call. The two delegate frames
// remain independently decodable at their respective execution positions.
contract Split {
    event Upgraded(address indexed implementation);
    address immutable second;

    constructor(address a, address b) {
        ERC1967Utils.upgradeToAndCall(a, "");
        second = b;
    }

    fallback(bytes calldata data) external payable returns (bytes memory) {
        (bool ok,) = ERC1967Utils.getImplementation().delegatecall(data);
        require(ok);
        StorageSlot.getAddressSlot(ERC1967Utils.IMPLEMENTATION_SLOT).value = second;
        emit Upgraded(second);
        (bool success, bytes memory result) = ERC1967Utils.getImplementation().delegatecall(data);
        require(success);
        return result;
    }
}

contract Router {
    function invoke(address target) external payable returns (bytes memory) {
        (bool ok, bytes memory result) = target.call{value: msg.value}(abi.encodeCall(First.record, ()));
        require(ok);
        return result;
    }
}

// A single mutable selector keeps the loupe and cut history comparable.
contract OneSelector {
    struct Facet {
        address target;
        bytes4[] selectors;
    }

    struct Cut {
        address target;
        uint8 action;
        bytes4[] selectors;
    }

    event DiamondCut(Cut[] cuts, address init, bytes data);

    address private current;
    address private immutable owner = msg.sender;

    constructor(address initial) {
        change(initial);
    }

    function change(address next) public {
        require(msg.sender == owner && current != next);
        Cut[] memory cuts = new Cut[](1);
        cuts[0] = Cut(next, current == address(0) ? 0 : next == address(0) ? 2 : 1, selectors());
        current = next;
        emit DiamondCut(cuts, address(0), "");
    }

    function selectors() private pure returns (bytes4[] memory items) {
        items = new bytes4[](1);
        items[0] = First.record.selector;
    }

    function facets() external view returns (Facet[] memory rows) {
        rows = new Facet[](current == address(0) ? 0 : 1);
        if (current != address(0)) rows[0] = Facet(current, selectors());
    }

    function facetAddresses() external view returns (address[] memory items) {
        items = new address[](current == address(0) ? 0 : 1);
        if (current != address(0)) items[0] = current;
    }

    function facetFunctionSelectors(address target) external view returns (bytes4[] memory) {
        if (current != address(0) && current == target) return selectors();
        return new bytes4[](0);
    }

    function facetAddress(bytes4 selector) external view returns (address) {
        return selector == First.record.selector ? current : address(0);
    }

    function supportsInterface(bytes4 id) external pure returns (bool) {
        return id == 0x48e2b093;
    }

    fallback(bytes calldata data) external payable returns (bytes memory) {
        require(msg.sig == First.record.selector && current != address(0));
        (bool ok, bytes memory result) = current.delegatecall(data);
        require(ok);
        return result;
    }
}
