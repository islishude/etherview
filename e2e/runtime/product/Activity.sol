// SPDX-License-Identifier: MIT
pragma solidity =0.8.30;

contract Child {
    uint256 public counter;

    function bump() external {
        counter++;
    }
}

contract Factory {
    event Created(address indexed child);

    constructor() {
        create();
    }

    function create() public {
        Child child = new Child();
        child.bump();
        emit Created(address(child));
    }
}

contract Coin {
    event Transfer(address indexed from, address indexed to, uint256 amount);
    event Approval(address indexed owner, address indexed spender, uint256 amount);
    mapping(address => uint256) public balanceOf;

    constructor() {
        balanceOf[msg.sender] = 90;
        emit Transfer(address(0), msg.sender, 100);
        emit Approval(msg.sender, address(42), 20);
        emit Transfer(msg.sender, address(0), 10);
    }
}

contract Batch {
    function supportsInterface(bytes4 id) external pure returns (bool) {
        return id == 0xd9b67a26 || id == 0x01ffc9a7;
    }
    event TransferBatch(
        address indexed operator, address indexed from, address indexed to, uint256[] ids, uint256[] amounts
    );
    event ApprovalForAll(address indexed account, address indexed operator, bool approved);
    address private owner;

    constructor() {
        owner = msg.sender;
        uint256[] memory ids = new uint256[](3);
        uint256[] memory amounts = new uint256[](3);
        ids[0] = 11;
        ids[1] = 12;
        ids[2] = 13;
        amounts[0] = 17;
        amounts[1] = 15;
        amounts[2] = 8;
        emit TransferBatch(msg.sender, address(0), msg.sender, ids, amounts);
        emit ApprovalForAll(msg.sender, address(42), true);
    }

    function balanceOf(address holder, uint256 id) external view returns (uint256) {
        require(id != 13);
        return holder == owner ? (id == 11 ? 17 : 15) : 0;
    }
}

contract Picture {
    event Transfer(address indexed from, address indexed to, uint256 indexed tokenId);
    event MetadataUpdate(uint256 tokenId);
    address public owner;
    string private location;

    constructor(string memory initial) {
        location = initial;
        owner = msg.sender;
        emit Transfer(address(0), owner, 1);
    }

    function supportsInterface(bytes4 id) external pure returns (bool) {
        return id == 0x80ac58cd || id == 0x01ffc9a7 || id == 0x49064906;
    }

    function ownerOf(uint256) external view returns (address) {
        return owner;
    }

    function tokenURI(uint256) external view returns (string memory) {
        return location;
    }

    function update(string calldata value) external {
        location = value;
        emit MetadataUpdate(1);
    }
}
