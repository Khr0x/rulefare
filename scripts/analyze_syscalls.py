import collections
import pathlib
import re
import sys


def complete_calls(lines):
    """Join interleaved strace records by thread, preserving syscall entry order."""
    records, pending = [], {}
    for line in lines:
        resumed = re.match(r'\s*(\d+)\s+<\.\.\. (\w+) resumed>(.*)', line)
        if resumed:
            pid, call, tail = resumed.groups()
            assert pid in pending, line
            index, expected = pending.pop(pid)
            assert call == expected, line
            records[index] += tail
            assert not records[index].endswith('<unfinished ...>'), records[index]
            continue
        unfinished = re.match(r'\s*(\d+)\s+(\w+)\(.*<unfinished \.\.\.>$', line)
        if unfinished:
            pid, call = unfinished.groups()
            assert pid not in pending, line
            pending[pid] = (len(records), call)
            line = line.removesuffix(' <unfinished ...>')
        records.append(line)
    # A runtime poll can remain blocked when the process exits. Other missing
    # completions mean incomplete evidence and must fail closed.
    for index, call in pending.values():
        assert call in {'epoll_pwait', 'epoll_wait', 'epoll_pwait2'}, records[index]
    return records


def analyze(lines):
    records = complete_calls(lines)
    eventfds = set()
    windows = {}
    counts = collections.defaultdict(collections.Counter)
    active = None
    for line in records:
        match = re.search(r'\beventfd2?\([^)]*\)\s*=\s*(\d+)', line)
        if match:
            eventfds.add(int(match.group(1)))
        match = re.search(r'\bclose\((\d+)\)', line)
        if match:
            eventfds.discard(int(match.group(1)))
        match = re.search(r'\bdup\((\d+)\)\s*=\s*(\d+)', line)
        if match:
            old, new = (int(group) for group in match.groups())
            if old in eventfds:
                eventfds.add(new)
            else:
                eventfds.discard(new)
        match = re.search(r'\bdup[23]\((\d+),\s*(\d+)(?:\s*,\s*[^)]*)?\)\s*=\s*(\d+)', line)
        if match:
            old, new = int(match.group(1)), int(match.group(2))
            if old in eventfds:
                eventfds.add(new)
            else:
                eventfds.discard(new)

        marker = re.search(r'write\(2, "RULEFARE_IO_(BEGIN|END) (\w+)\\n"', line)
        if marker:
            kind, name = marker.groups()
            if kind == 'BEGIN':
                assert active is None and name not in windows, line
                active = name
                windows[name] = []
            else:
                assert active == name, line
                active = None
            continue
        if active is not None:
            windows[active].append(line)
            match = re.match(r'\s*\d+\s+(\w+)\(', line)
            if match:
                name_of_call = match[1]
                if name_of_call == 'mmap':
                    assert 'MAP_ANONYMOUS' in line and re.search(r', -1, 0\)', line), line
                    name_of_call = 'mmap_anonymous'
                if name_of_call in ('read', 'write'):
                    fd_match = re.match(r'\s*\d+\s+(?:read|write)\((\d+),', line)
                    if fd_match and int(fd_match.group(1)) in eventfds:
                        # Go's runtime wakes the netpoller through an eventfd.
                        # This is internal synchronization, not external I/O.
                        name_of_call = 'eventfd_' + name_of_call
                counts[active][name_of_call] += 1
    assert active is None
    assert set(windows) == {'control', 'repeated100', 'unique100', 'unique10000', 'invalid', 'no_match'}
    control = '\n'.join(windows['control'])
    assert re.search(r'openat\(.*testdata/schema.json', control), 'file positive control absent'
    assert 'socket(AF_INET' in control, 'network positive control absent'
    rows = ['Positive control: file open and network socket observed.']
    for name, lines in windows.items():
        if name == 'control':
            continue
        for line in lines:
            if not re.match(r'\s*\d+\s+(\w+)\(', line):
                assert '--- SIG' in line or '+++ exited' in line, line
        calls = counts[name]
        rows.append(f'{name}: observed={dict(calls)}')
        assert not (set(calls) - {
            'epoll_pwait', 'epoll_wait', 'epoll_pwait2', 'mmap_anonymous',
            'eventfd_read', 'eventfd_write',
        }), (name, calls)
    rows.append(
        'PASS: no file access, external descriptor reads/writes or network calls '
        'in Evaluate windows; marker writes and Go runtime eventfd wakeups excluded.'
    )
    return '\n'.join(rows) + '\n'


if __name__ == "__main__":
    root = pathlib.Path(sys.argv[1])
    text = analyze((root / "syscalls.txt").read_text().splitlines())
    (root / "io-summary.txt").write_text(text)
    print(text, end="")
