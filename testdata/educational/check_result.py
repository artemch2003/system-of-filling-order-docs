"""Check the known synthetic supplier blank sent by the educational smoke test."""
from decimal import Decimal
import io
import sys
import xml.etree.ElementTree as ET
import zipfile


def main():
    namespace = {"s": "http://schemas.openxmlformats.org/spreadsheetml/2006/main"}
    with zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read())) as archive:
        sheet = ET.fromstring(archive.read("xl/worksheets/sheet1.xml"))
    cell = sheet.find('.//s:c[@r="D2"]', namespace)
    if cell is None or cell.get("t", "n") != "n":
        raise SystemExit("FAIL: expected a numeric cell at D2")
    value = cell.findtext("s:v", namespaces=namespace)
    if not value or Decimal(value) != 10:
        raise SystemExit(f"FAIL: D2 = {value!r}, expected 10")
    print("PASS: blank.xlsx D2 = 10")


if __name__ == "__main__":
    main()
