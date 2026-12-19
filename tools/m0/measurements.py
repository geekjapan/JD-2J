"""Check raw JD trials and print minimum, median and maximum per profile."""

import argparse
import json
from pathlib import Path
from statistics import median


def checked_trials(data):
    samples = data['samples']
    size = data['size']
    if size != 32 * 1024**2 or len(samples) != 10:
        raise ValueError('expected ten 32 MiB trials')
    results = {'cold': [], 'warm': []}
    for i, row in enumerate(samples):
        profile = ('cold', 'warm')[i % 2]
        if (
            row['profile'] != profile
            or row['trial'] != i // 2 + 1
            or bool(row['cache_entries']) != (profile == 'warm')
            or row['hosts'] != 3544
        ):
            raise ValueError('wrong trial order, profile or registry')
        events = row['events']
        if row['verified_files'] != 3 or len(events) != 6:
            raise ValueError('incomplete trial')
        parallel = []
        for count in (1, 2):
            for n in range(count):
                requests = [e for e in events if e['path'] == f'/sample-{count}-{n}.bin']
                if [e['method'] for e in requests] != ['HEAD', 'GET'] or requests[1]['bytes'] != size:
                    raise ValueError('unexpected request sequence or byte count')
                if count == 2:
                    parallel.append(requests[1])
        overlap = min(e['end'] for e in parallel) - max(e['start'] for e in parallel)
        if row['overlap_ns'] != overlap or overlap <= 0:
            raise ValueError('missing parallel evidence')
        tree = row['processes_kib'].values()
        single, multiple = row['transfer_ns']
        values = dict(
            start_ms=row['startup_ns'] / 1e6,
            rss_MB=sum(p['Rss'] for p in tree) * 1024 / 1e6,
            pss_MB=sum(p['Pss'] for p in tree) * 1024 / 1e6,
            single_s=single / 1e9,
            parallel_s=multiple / 1e9,
            single_MiBs=32e9 / single,
            parallel_MiBs=64e9 / multiple,
            overlap_s=overlap / 1e9,
        )
        if min(values.values()) <= 0:
            raise ValueError('invalid measurement')
        results[profile].append(values)
    return results


def summarize(results):
    return {
        name: {
            metric: [round(f(row[metric] for row in trials), 3) for f in (min, median, max)]
            for metric in trials[0]
        }
        for name, trials in results.items()
    }


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('data', type=Path)
    parser.add_argument('--public', action='store_true', help='emit per-trial values without IDs or HTTP logs')
    args = parser.parse_args()
    measurements = checked_trials(json.loads(args.data.read_bytes()))
    print(json.dumps(measurements if args.public else summarize(measurements), indent=2))
