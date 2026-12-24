#!/usr/bin/env python3
"""The guides carry the examples unchanged, their links lead somewhere, and
sing-box accepts the examples.

usage: check-docs.py [SING_BOX]
"""
import json
import os
import re
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
EXAMPLES = ['server', 'client']


def read(*path):
    with open(os.path.join(ROOT, *path), encoding='utf-8') as f:
        return f.read()


def main():
    examples = [json.loads(read('examples', f'{name}.json')) for name in EXAMPLES]
    for page in ('README.md', 'README.zh-CN.md', 'COMPAT.md'):
        text = read(page)
        if page != 'COMPAT.md':
            blocks = [json.loads(block) for block in re.findall(r'^```json\n(.*?)^```', text, re.S | re.M)]
            assert blocks == examples, f'{page}: the JSON blocks differ from examples/'
            assert read('examples', 'manbo.service') in text, f'{page}: the unit differs from examples/'
        for link in re.findall(r'\]\((?!https?:|#)([^)#]+)', text):
            assert os.path.exists(os.path.join(ROOT, link)), f'{page}: no such file: {link}'
    tests = '\n'.join(read(d, f) for d in ('internal/mimic', 'cmd/manbo') for f in os.listdir(os.path.join(ROOT, d))
                      if f.endswith('_test.go')) + read('test/interop.py')
    for name in re.findall(r'`((?:Test|Fuzz|case_)\w+)`', read('COMPAT.md')):
        assert re.search(rf'\b(func|def) {name}\(', tests), f'COMPAT.md: no such test: {name}'

    if len(sys.argv) > 1:
        with tempfile.TemporaryDirectory() as directory:
            key, cert = os.path.join(directory, 'key.pem'), os.path.join(directory, 'cert.pem')
            subprocess.run(['openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1',
                            '-nodes', '-subj', '/CN=example.com', '-keyout', key, '-out', cert],
                           check=True, stderr=subprocess.DEVNULL)
            for name in EXAMPLES:
                path = os.path.join(directory, f'{name}.json')
                with open(path, 'w', encoding='utf-8') as f:
                    f.write(read('examples', f'{name}.json').replace('/etc/hachimi/cert.pem', cert)
                            .replace('/etc/hachimi/key.pem', key))
                subprocess.run([os.path.abspath(sys.argv[1]), 'check', '-c', path], check=True)
    print('PASS')


if __name__ == '__main__':
    main()
