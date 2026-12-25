#!/usr/bin/env python3
"""Evaluate local Vision OCR on ten synthetic screenshots with known fields."""
import json
from pathlib import Path
import subprocess
import tempfile
import unicodedata

from PIL import Image, ImageDraw, ImageFont

ROOT = Path(__file__).resolve().parents[1]
CASES = [
    ("go", "What happens when the parent context is canceled?", "The child observes cancellation.", False),
    ("java", "Why can a volatile counter lose updates?", "The increment is a read and a write.", False),
    ("postgres", "Where should the outbox row be written?", "Inside the same transaction.", False),
    ("rag", "What did the model actually receive?", "Only a section title.", False),
    ("go", "Explain how a worker exits after a timeout.", "", False),
    ("go", "如何让阻塞发送响应取消？", "同时监听取消信号。", True),
    ("java", "为什么复合操作可能丢失更新？", "因为读和写可以交错。", True),
    ("postgres", "发件箱记录应当何时入库？", "与业务记录一起提交。", True),
    ("rag", "如何核对输入片段里的证据？", "先找到支持结论的原句。", True),
    ("go", "怎么限制并发任务数量？", "", True),
]


def normalize(text):
    text = unicodedata.normalize("NFKC", text)
    return "".join(text.split())


def main():
    totals = dict.fromkeys(("topic", "question", "answer"), 0)
    results = []
    with tempfile.TemporaryDirectory(prefix="pa-w11-ocr-") as folder:
        path = Path(folder)
        cli = path / "personal-agent"
        subprocess.run(["go", "build", "-o", cli, "./cmd/personal-agent"], cwd=ROOT, check=True)
        fonts = Path("/System/Library/Fonts")
        latin = ImageFont.truetype(str(fonts / "Supplemental/Arial.ttf"), 34)
        chinese = ImageFont.truetype(str(fonts / "STHeiti Medium.ttc"), 36)
        for i, (topic, question, answer, zh) in enumerate(CASES, 1):
            photo = path / (f"case-{i}.jpg" if i % 2 else f"case-{i}.png")
            expected = {"topic": topic, "question": question, "answer": answer}
            names = ("考点", "题干", "我的答案") if zh else ("Topic", "Question", "My Answer")
            canvas = Image.new("RGB", (1200, 310), (250, 250, 250) if i % 3 else (238, 238, 238))
            draw = ImageDraw.Draw(canvas)
            for row, (label, value) in enumerate(zip(names, expected.values())):
                if value:
                    draw.text((52, 48 + row * 84), f"{label}: {value}", font=chinese if zh else latin, fill=(22, 25, 28))
            canvas.save(photo, quality=82)
            done = subprocess.run([cli, "screenshot", photo], text=True, capture_output=True)
            actual = json.loads(done.stdout.removeprefix("/mistake draft ")) if done.returncode == 0 else {}
            result = {key: normalize(actual.get(key, "")) == normalize(value) and bool(actual) for key, value in expected.items()}
            results.append(result)
            for key, ok in result.items():
                totals[key] += ok
            if not all(result.values()):
                print(json.dumps({"case": i, "matched": result, "actual": actual, "error": done.stderr.strip()}, ensure_ascii=False))
    print(json.dumps({"screenshots": len(CASES), "all_fields_correct": sum(all(r.values()) for r in results),
                      "fields_correct": totals, "matched_fields": sum(totals.values()), "total_fields": 3 * len(CASES)}))
    if sum(totals.values()) != 3 * len(CASES):
        raise SystemExit("Synthetic screenshot regression detected")


if __name__ == "__main__":
    main()
