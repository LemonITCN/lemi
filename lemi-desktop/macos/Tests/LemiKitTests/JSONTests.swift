import XCTest
@testable import LemiKit

final class JSONTests: XCTestCase {
    @MainActor func testRoundTrip() throws {
        let src = #"{"id":17,"m":"api","p":{"s":"中文\n\"引号\"\\","a":[1,2.5,true,null,{"x":-3e2}],"e":"\ud83d\ude00"}}"#
        let j = try JSON.parse(src)
        XCTAssertEqual(j["id"].int, 17)
        XCTAssertEqual(j["p"]["s"].string, "中文\n\"引号\"\\")
        XCTAssertEqual(j["p"]["a"][1].double, 2.5)
        XCTAssertEqual(j["p"]["a"][4]["x"].double, -300)
        XCTAssertEqual(j["p"]["e"].string, "😀")
        let enc = j.encoded()
        XCTAssertFalse(enc.contains("\n"), "NDJSON 一行一条，编码结果不能有原始换行")
        XCTAssertEqual(try JSON.parse(enc), j)
    }

    @MainActor func testKeyOrderKept() throws {
        let j = try JSON.parse(#"{"_id":1,"b":2,"a":3}"#)
        XCTAssertEqual(j.keys, ["_id", "b", "a"])
        XCTAssertEqual(j.encoded(), #"{"_id":1,"b":2,"a":3}"#)
    }

    @MainActor func testInvalid() {
        XCTAssertThrowsError(try JSON.parse("{\"a\":"))
        XCTAssertThrowsError(try JSON.parse("[1,]x"))
    }

    @MainActor func testCellText() {
        XCTAssertEqual(CellText.display(.null, nullText: "NULL").0, "NULL")
        XCTAssertEqual(CellText.display(["$bin": "AQID", "len": 3], nullText: "").0, "0x010203")
        XCTAssertEqual(CellText.display("a\nb", nullText: "").0, "a ↵ b")
        XCTAssertEqual(CellText.parseTSV("a\t\"b\nc\"\n1\t2\n"), [["a", "b\nc"], ["1", "2"]])
    }

    @MainActor func testGridModelEdits() {
        let m = GridModel()
        m.setData(columns: [ResultColumn(name: "id", kind: "int"), ResultColumn(name: "name")], rows: [["1", "a"], ["2", "b"]])
        m.set(0, 1, "x")
        XCTAssertEqual(m.changeCount, 1)
        m.set(0, 1, "a")
        XCTAssertEqual(m.changeCount, 0, "改回原值不算改动")
        m.set(1, 1, "y")
        m.addRow()
        m.toggleDelete([0])
        XCTAssertEqual(m.changeCount, 3)
        let p = m.editsPayload().arrayValue
        XCTAssertEqual(p.map { $0["op"].str }, ["update", "insert", "delete"])
        XCTAssertEqual(p[0]["set"]["1"].str, "y")
        XCTAssertEqual(p[0]["row"][1].str, "b")
        XCTAssertEqual(p[1]["values"].keys, [], "新行没改过的列用默认值，不写")
        XCTAssertEqual(p[2]["row"].arrayValue.count, 2)
        m.undo()
        XCTAssertEqual(m.value(1, 1), "b")
    }
}
