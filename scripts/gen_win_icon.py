#!/usr/bin/env python3
"""
Generate multi-size Windows .ico and a valid windows/amd64 COFF .syso resource file
containing RT_ICON (3) and RT_GROUP_ICON (14) so Go embeds the icon into Plainote.exe.
"""
import io
import os
import struct
from PIL import Image

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC_IMG = os.path.join(ROOT, "assets", "icon-p-monogram.jpg")
OUT_ICO = os.path.join(ROOT, "assets", "plainote.ico")
OUT_SYSO = os.path.join(ROOT, "cmd", "plainote-win", "rsrc_windows_amd64.syso")

SIZES = [16, 32, 48, 64, 128, 256]

def build_ico_frames():
    im = Image.open(SRC_IMG).convert("RGBA")
    frames = []
    for sz in SIZES:
        buf = io.BytesIO()
        im.resize((sz, sz), Image.LANCZOS).save(buf, format="PNG")
        frames.append((sz, buf.getvalue()))

    # Write standard .ico file
    header = struct.pack("<HHH", 0, 1, len(frames))
    offset = 6 + 16 * len(frames)
    entries = bytearray()
    blobs = bytearray()
    for sz, png in frames:
        dim = 0 if sz == 256 else sz
        entries += struct.pack("<BBBBHHII", dim, dim, 0, 0, 1, 32, len(png), offset)
        blobs += png
        offset += len(png)
    with open(OUT_ICO, "wb") as f:
        f.write(header + entries + blobs)
    return frames

def build_group_icon_data(frames):
    # GRPICONDIR + GRPICONDIRENTRY[]
    out = bytearray(struct.pack("<HHH", 0, 1, len(frames)))
    for idx, (sz, png) in enumerate(frames, start=1):
        dim = 0 if sz == 256 else sz
        out += struct.pack("<BBBBHHIH", dim, dim, 0, 0, 1, 32, len(png), idx)
    return bytes(out)

def build_rsrc_section(resources):
    """
    resources: sorted dict { type_id: { name_id: { lang_id: bytes } } }
    Returns (rsrc_bytes, reloc_offsets) where reloc_offsets are offsets of
    IMAGE_RESOURCE_DATA_ENTRY.OffsetToData needing IMAGE_REL_AMD64_ADDR32NB.
    """
    # Layout:
    # 1. Root directory (type level)
    # 2. Name directories (one per type)
    # 3. Lang directories (one per (type, name))
    # 4. Data entries (16 bytes each)
    # 5. Raw data blobs (4-byte aligned)
    type_ids = sorted(resources.keys())

    def dir_size(n):
        return 16 + 8 * n

    pos = 0
    root_off = pos
    pos += dir_size(len(type_ids))

    type_dir_offs = {}
    for tid in type_ids:
        type_dir_offs[tid] = pos
        pos += dir_size(len(resources[tid]))

    lang_dir_offs = {}
    for tid in type_ids:
        for nid in sorted(resources[tid].keys()):
            lang_dir_offs[(tid, nid)] = pos
            pos += dir_size(len(resources[tid][nid]))

    data_entry_offs = {}
    for tid in type_ids:
        for nid in sorted(resources[tid].keys()):
            for lid in sorted(resources[tid][nid].keys()):
                data_entry_offs[(tid, nid, lid)] = pos
                pos += 16

    # Align raw blobs to 4 bytes
    while pos % 4 != 0:
        pos += 1

    blob_offs = {}
    for tid in type_ids:
        for nid in sorted(resources[tid].keys()):
            for lid in sorted(resources[tid][nid].keys()):
                blob_offs[(tid, nid, lid)] = pos
                pos += len(resources[tid][nid][lid])
                while pos % 4 != 0:
                    pos += 1

    buf = bytearray(pos)
    reloc_offsets = []

    def write_dir(off, entries):
        # IMAGE_RESOURCE_DIRECTORY: Characteristics, TimeDateStamp, Major, Minor, NamedCount, IdCount
        struct.pack_into("<IIHHHH", buf, off, 0, 0, 0, 0, 0, len(entries))
        p = off + 16
        for entry_id, target_off, is_dir in entries:
            val = target_off | (0x80000000 if is_dir else 0)
            struct.pack_into("<II", buf, p, entry_id, val)
            p += 8

    # Write root dir
    write_dir(root_off, [(tid, type_dir_offs[tid], True) for tid in type_ids])

    # Write name dirs
    for tid in type_ids:
        nids = sorted(resources[tid].keys())
        write_dir(type_dir_offs[tid], [(nid, lang_dir_offs[(tid, nid)], True) for nid in nids])

    # Write lang dirs
    for tid in type_ids:
        for nid in sorted(resources[tid].keys()):
            lids = sorted(resources[tid][nid].keys())
            write_dir(lang_dir_offs[(tid, nid)], [(lid, data_entry_offs[(tid, nid, lid)], False) for lid in lids])

    # Write data entries & blobs
    for tid in type_ids:
        for nid in sorted(resources[tid].keys()):
            for lid in sorted(resources[tid][nid].keys()):
                de_off = data_entry_offs[(tid, nid, lid)]
                b_off = blob_offs[(tid, nid, lid)]
                data = resources[tid][nid][lid]
                # OffsetToData (relocated via ADDR32NB), Size, CodePage, Reserved
                struct.pack_into("<IIII", buf, de_off, b_off, len(data), 0, 0)
                reloc_offsets.append(de_off)
                buf[b_off:b_off + len(data)] = data

    return bytes(buf), reloc_offsets

def write_coff_amd64_syso(rsrc_bytes, reloc_offsets, out_path):
    # COFF Header (20 bytes) + 1 Section Header (.rsrc, 40 bytes) + raw .rsrc + relocs + 1 symbol (18 bytes) + string table (4 bytes)
    IMAGE_FILE_MACHINE_AMD64 = 0x8664
    IMAGE_SCN_CNT_INITIALIZED_DATA = 0x00000040
    IMAGE_SCN_MEM_READ = 0x40000000
    IMAGE_REL_AMD64_ADDR32NB = 0x0003

    raw_ptr = 20 + 40
    reloc_ptr = raw_ptr + len(rsrc_bytes)
    sym_ptr = reloc_ptr + 10 * len(reloc_offsets)

    coff_hdr = struct.pack(
        "<HHIIIHH",
        IMAGE_FILE_MACHINE_AMD64,
        1,          # NumberOfSections
        0,          # TimeDateStamp
        sym_ptr,    # PointerToSymbolTable
        1,          # NumberOfSymbols
        0,          # SizeOfOptionalHeader
        0,          # Characteristics
    )
    sec_hdr = struct.pack(
        "<8sIIIIIIHHI",
        b".rsrc\x00\x00\x00",
        0,                      # VirtualSize
        0,                      # VirtualAddress
        len(rsrc_bytes),        # SizeOfRawData
        raw_ptr,                # PointerToRawData
        reloc_ptr,              # PointerToRelocations
        0,                      # PointerToLinenumbers
        len(reloc_offsets),     # NumberOfRelocations
        0,                      # NumberOfLinenumbers
        IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ,
    )
    relocs = bytearray()
    for off in reloc_offsets:
        # VirtualAddress, SymbolTableIndex (0 = .rsrc), Type
        relocs += struct.pack("<IIH", off, 0, IMAGE_REL_AMD64_ADDR32NB)

    # Symbol 0: ".rsrc" section symbol
    sym = struct.pack("<8sIhhBB", b".rsrc\x00\x00\x00", 0, 1, 0, 3, 0)
    strtab = struct.pack("<I", 4)

    with open(out_path, "wb") as f:
        f.write(coff_hdr + sec_hdr + rsrc_bytes + relocs + sym + strtab)

def main():
    frames = build_ico_frames()
    group_data = build_group_icon_data(frames)
    LANG_NEUTRAL = 0x0409
    RT_ICON = 3
    RT_GROUP_ICON = 14

    resources = {
        RT_ICON: {idx: {LANG_NEUTRAL: png} for idx, (_, png) in enumerate(frames, start=1)},
        RT_GROUP_ICON: {1: {LANG_NEUTRAL: group_data}},
    }
    rsrc_bytes, relocs = build_rsrc_section(resources)
    write_coff_amd64_syso(rsrc_bytes, relocs, OUT_SYSO)
    print(f"Generated {OUT_ICO} ({os.path.getsize(OUT_ICO)} bytes) and {OUT_SYSO} ({os.path.getsize(OUT_SYSO)} bytes, {len(relocs)} relocs)")

if __name__ == "__main__":
    main()
