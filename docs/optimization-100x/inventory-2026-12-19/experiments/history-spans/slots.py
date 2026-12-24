"""Logical retained data and an allocation-slot model, not an RSS measurement."""
import argparse
from bisect import bisect_left
from pathlib import Path
import re

# Go 1.27.4, src/internal/runtime/gc/sizeclasses.go, SizeClassToSize.
CLASSES = (
    0, 8, 16, 24, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176, 192, 208,
    224, 240, 256, 288, 320, 352, 384, 416, 448, 480, 512, 576, 640, 704,
    768, 896, 1024, 1152, 1280, 1408, 1536, 1792, 2048, 2304, 2688, 3072,
    3200, 3456, 4096, 4864, 5376, 6144, 6528, 6784, 6912, 8192, 9472,
    9728, 10240, 10880, 12288, 13568, 14336, 16384, 18432, 19072, 20480,
    21760, 24576, 27264, 28672, 32768,
)
GROUPS = 128
TIME = 192 * 1024
RANGES = 512
LABEL_BITS = (RANGES - 1) * 8
LIMIT = 352 * 1024
INDEX = 104 * GROUPS + 96
TIMES = 8 + 24 + 2 * 101 * 8 + 24 + 8 + 8
GROUP_ARRAY = GROUPS * 24
HEAD = 101 * 14


def require(ok, msg):
    if not ok:
        raise ValueError(msg)


def check_version(src):
    text = (src / 'internal/runtime/gc/sizeclasses.go').read_text()
    line = next(l for l in text.splitlines() if l.startswith('var SizeClassToSize '))
    require(tuple(map(int, re.findall(r'\d+', line.split('{', 1)[1]))) == CLASSES, 'slot table changed')
    require(re.search(r'PageShift\s*=\s*13\b', text), 'page size changed')
    text = (src / 'internal/runtime/gc/malloc.go').read_text()
    require(re.search(r'MallocHeaderSize\s*=\s*8\b', text), 'header changed')
    require('MinSizeForMallocHeader = goarch.PtrSize * goarch.PtrBits' in text, 'header threshold changed')


def slot(n, scanned=False):
    if not n:
        return 0
    # Tiny non-pointer objects can share a 16-byte allocation.
    if n < 16:
        return 16
    if n > 32768 - 8:
        return ((n + 8191) // 8192) * 8192
    size = n + (8 if scanned and n > 512 else 0)
    return CLASSES[bisect_left(CLASSES, size)]


def label(n, spans):
    if not (0 < n <= LABEL_BITS):
        return 0
    if spans == 32:
        bits = n * min(5, LABEL_BITS // n)
    elif spans == 64:
        bits = min(n * 6, LABEL_BITS)
    else:
        raise ValueError('spans')
    return (bits + 7) // 8 + 1


def model(spans, n, stream, count, edge, sparse=False):
    # Full owners, group streams, two edges, retained ranges.
    pointers = [INDEX, TIMES, GROUP_ARRAY, GROUP_ARRAY, GROUPS * 32 + spans * 64]
    buffers = [512] * GROUPS + [edge, edge] + [stream] * count + [label(n, spans)] * (GROUPS-count if sparse else GROUPS)
    require(stream * count <= TIME and edge <= HEAD and count <= GROUPS, 'budget')
    logical = sum(pointers) + sum(buffers)
    slots = sum(slot(s, True) for s in pointers) + sum(map(slot, buffers))
    require(logical <= LIMIT, 'logical limit')
    return logical, slots


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go-src', type=Path)
    args = parser.parse_args()
    if args.go_src:
        check_version(args.go_src)
    print('History index per target, bytes. Slots estimated, Darwin arm64 Go 1.27.4.')
    print('spans  runRanges  class  fixture_logical  fixture_slots')
    for m in (32, 64):
        fixture = model(m, LABEL_BITS // (5 if m == 32 else 6), TIME // GROUPS, GROUPS, HEAD)
        require(fixture == ((357892, 359040) if m == 32 else (359940, 361984)), 'fixture')
        fixed = GROUPS * 32 + m * 64
        print(m, fixed, slot(fixed, True), *fixture)
    sparse = model(64, LABEL_BITS//6, TIME, 1, HEAD, True)
    require(sparse[0] == 359428, 'sparse logical maximum')
    print('sparse_fixture', *sparse)
    print('rows_per_group  label32  label64  logical_delta  slot_delta')
    deltas = []
    for n in range(LABEL_BITS + 2):
        a, b = label(n, 32), label(n, 64)
        require(0 <= a <= b <= 512, 'label budget')
        # A positive group has a tiny allocation at the lowest densities in both layouts.
        # Use +16 for a new tiny object and 0 for a potentially shared old one.
        lo = 0 if a < 16 else slot(a)
        change = (2048 + (b - a) * GROUPS, 2944 + (slot(b) - lo) * GROUPS)
        deltas.append(change)
        if n in (0, 390, 781, 800, 1562, 2045, 2050, 4088, 4089):
            print(n, a, b, *change)
    maximum = tuple(map(max, zip(*deltas)))
    require(maximum == (34688, 31616), 'increment')
    print('max_extra_logical max_extra_slots')
    print(*maximum)
    print('rows_per_group  exact_streams  logical32  slots32  logical64  slots64  sparse_logical  sparse_slots')
    for n in (800, 2050):
        require(n * GROUPS > TIME // 2, 'must not use packed order')
        stream = 5 * n + 4
        count = TIME // stream
        print(n, count, *(x for m in (32, 64) for x in model(m, n, stream, count, 768)), *model(64, n, stream, count, 768, True))
    # A conservative upper bound for the size-class rounding of any one
    # of the 128 group streams. Test just the left endpoint of each step.
    for n in [1] + [a + 1 for a in CLASSES[1:-1]] + list(range(32769, TIME + 1, 8192)):
        require(4 * slot(n) <= 5 * n + 60, 'rounding envelope')
    bound = 5 * TIME // 4 + 15 * GROUPS
    fixed = model(64, 800, 0, 0, HEAD)[1]
    print('all_stream_slots_bound  partial_index_slots_bound')
    print(bound, fixed + bound)


if __name__ == '__main__':
    main()
