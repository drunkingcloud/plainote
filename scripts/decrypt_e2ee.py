#!/usr/bin/env python3
"""
Plainote E2EE 独立离线解密工具（应急抢救脚本，不依赖 Plainote 软件本身）
用法：
  python3 scripts/decrypt_e2ee.py <e2ee.json路径> <密文.enc路径> <相对路径如 2026-12-29.md>

依赖：pip install cryptography
"""
import base64
import getpass
import hashlib
import json
import sys

try:
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
except ImportError:
    print("请先安装 cryptography: pip install cryptography", file=sys.stderr)
    sys.exit(1)

MAGIC = b"PLNE1"
MASTER_AAD = b"plainote-e2ee-master-key-v1"

def decrypt_plne1(key: bytes, blob: bytes, aad: bytes) -> bytes:
    if len(blob) < 5 + 12 + 16 or blob[:5] != MAGIC:
        raise ValueError("不是有效的 PLNE1 密文格式")
    nonce = blob[5:17]
    ct = blob[17:]
    return AESGCM(key).decrypt(nonce, ct, aad)

def main():
    if len(sys.argv) < 4:
        print("用法: python3 decrypt_e2ee.py <e2ee.json> <file.md.enc> <相对路径如 2026-12-29.md>")
        sys.exit(1)
    meta_path, enc_path, rel_path = sys.argv[1], sys.argv[2], sys.argv[3]
    with open(meta_path, "r", encoding="utf-8") as f:
        meta = json.load(f)
    password = getpass.getpass("输入 Plainote 端到端加密主密码: ")
    salt = base64.b64decode(meta["salt"])
    wrapped = base64.b64decode(meta["wrappedKey"])
    iters = int(meta.get("iterations", 600000))
    kek = hashlib.pbkdf2_hmac("sha256", password.encode("utf-8"), salt, iters, dklen=32)
    dek = decrypt_plne1(kek, wrapped, MASTER_AAD)

    with open(enc_path, "rb") as f:
        blob = f.read()
    plain = decrypt_plne1(dek, blob, rel_path.encode("utf-8"))
    sys.stdout.buffer.write(plain)

if __name__ == "__main__":
    main()
