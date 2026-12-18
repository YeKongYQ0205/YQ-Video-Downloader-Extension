"""检查发行版 EXE 的真实消息管道。只发送握手前的测试数据，不登记宿主、不进入个人任务。"""
import argparse
import base64
import hashlib
import json
from pathlib import Path
import struct
import subprocess


def origin(directory):
    manifest = json.loads((directory / "extension" / "manifest.json").read_text(encoding="utf-8"))
    digest = hashlib.sha256(base64.b64decode(manifest["key"], validate=True)).hexdigest()[:32]
    identity = "".join(chr(ord("a") + int(n, 16)) for n in digest)
    return f"chrome-extension://{identity}/"


def run_host(directory, args, payload=b""):
    native = directory.resolve() / "native"
    result = subprocess.run([str(native / "VideoBatch.exe"), *args], cwd=native, input=payload,
                            capture_output=True, timeout=20, creationflags=subprocess.CREATE_NO_WINDOW)
    assert result.returncode == 0 and not result.stderr, "宿主异常退出或写入标准错误"
    data = result.stdout
    frames = []
    while data:
        length, = struct.unpack_from("<I", data)
        assert 0 < length <= 1024 * 1024 and len(data) >= length + 4, "宿主响应帧长度异常"
        frames.append(json.loads(data[4:4 + length].decode("utf-8")))
        data = data[4 + length:]
    return frames


def frame(data):
    return struct.pack("<I", len(data)) + data


def check(directory):
    valid = origin(directory)
    for args in ([], ["chrome-extension://" + "a" * 32 + "/"], [valid, "--parent-window=invalid"]):
        assert not run_host(directory, args), "接受了无效的浏览器来源或参数"
    print("PASS 3 种无效启动参数均无输出")
    args = [valid, "--parent-window=0"]
    for payload in (b"", b"\x01", frame(b""), struct.pack("<I", 512 * 1024 + 1), frame(b"{}")[:-1], frame(b"{")):
        frames = run_host(directory, args, payload)
        assert len(frames) == 1 and frames[0]["status"] == "blocked" and frames[0]["needsProfile"] is True
    print("PASS 正常握手、截断帧头、空帧、过长帧、截断正文、非法 JSON")
    for command in ({"action": "profile", "id": "invalid"}, {"action": "search", "id": "a" * 32}):
        frames = run_host(directory, args, frame(json.dumps(command).encode("utf-8")))
        assert len(frames) == 2 and frames[0]["needsProfile"] is True
        assert frames[1]["status"] == "blocked" and not frames[1].get("needsProfile")
    print("PASS 无效配置标识、握手前越序操作均被拒绝")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="包含 extension 和 native 的发行目录")
    check(parser.parse_args().directory)
