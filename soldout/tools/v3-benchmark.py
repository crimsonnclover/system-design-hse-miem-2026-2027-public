#!/usr/bin/env python3
"""Один воспроизводимый прогон V3. Удаляет только тома выделенного hw1-v3.
Запуск из soldout: python3 tools/v3-benchmark.py baseline uniform
Результаты каждого запуска неизменяемы: существующий каталог не перезаписывается.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time
import urllib.parse
import urllib.request

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('stage')
parser.add_argument('mode', choices=['uniform', 'hot'])
parser.add_argument('--source-manifest', type=Path, help='Сохранённые хэши исходников для повторного прогона ранее собранного образа')
parser.add_argument('--control', action='store_true', help='Контроль старого пути: storm.js, 20 итераций/с, 60 с')
args = parser.parse_args()
root = Path(__file__).resolve().parents[1]
os.chdir(root)
if not args.stage.replace('-', '').replace('_', '').isalnum():
    parser.error('stage должен содержать только буквы, цифры, - и _')
out = root.parent / 'hw/hw1/artifacts/v3' / args.stage / args.mode
out.mkdir(parents=True, exist_ok=False)
env = dict(os.environ, COMPOSE_PROJECT_NAME='hw1-v3', SEED_SEATS_PER_EVENT='4000',
           PSP_FAIL_RATE='0', PSP_DELAY_MS='300', MAILGW_FAIL_RATE='0',
           OTEL_NOISY_SAMPLER_ARG='1', EVENTBUS_BUFFER='40000')
compose = ['docker', 'compose', '-p', 'hw1-v3', '-f', 'docker-compose.yml',
           '-f', 'compose/lesson-02.yml', '-f', 'compose/lesson-04.yml', '-f', 'compose/lite.yml']

def run(cmd, file, check=True):
    with (out / file).open('w') as f:
        result = subprocess.run(cmd, env=env, stdout=f, stderr=subprocess.STDOUT)
    if check and result.returncode:
        raise RuntimeError(f'{file}: exit {result.returncode}')
    return result.returncode

def sql(query, file):
    return run(compose + ['exec', '-T', 'postgres', 'psql', '-X', '-U', 'soldout', '-d', 'soldout', '-v', 'ON_ERROR_STOP=1', '-c', query], file)

def get(url):
    with urllib.request.urlopen(url, timeout=35) as r:
        return r.read()

print(f'{args.stage}/{args.mode}: пересоздаю только стенд hw1-v3', flush=True)
run(compose + ['down', '--volumes', '--remove-orphans'], 'reset.txt')
run(compose + ['up', '-d', '--no-build', '--wait'], 'up.txt')
run(compose + ['config'], 'compose.yaml')
run(['docker', 'image', 'inspect', 'soldout:lesson-4', '--format', '{{.Id}}'], 'image.txt')
run(['git', 'rev-parse', 'HEAD'], 'base-commit.txt')
hashes = {str(p.relative_to(root)): hashlib.sha256(p.read_bytes()).hexdigest()
          for folder in ['internal', 'migrations', 'k6'] for p in (root/folder).rglob('*') if p.is_file() and 'results' not in p.parts}
if args.source_manifest:
    hashes = json.loads(args.source_manifest.read_text())
(out/'source-sha256.json').write_text(json.dumps(hashes, indent=2)+'\n')
sql('SELECT count(*) AS holds FROM holds; SELECT count(*) AS tickets FROM tickets; SELECT pg_stat_statements_reset();', 'initial.txt')
started = int(time.time())
(out/'metrics-before.txt').write_bytes(get('http://localhost:8080/metrics'))
summary_name = f'v3-{args.stage}-{args.mode}.json'
k6cmd = compose + ['--profile', 'load', 'run', '--rm', '--no-deps', '-e', 'SEATS_PER_EVENT=4000',
                  '-e', f'V3_MODE={args.mode}', '-e', 'V3_RATE=20', '-e', 'V3_DURATION=60s', '-e', 'V3_SEED=101',
                  'k6', 'run', f'--summary-export=/results/{summary_name}', '/scripts/v3.js']
if args.control:
    k6cmd = compose + ['--profile', 'load', 'run', '--rm', '--no-deps', '-e', 'SEATS_PER_EVENT=4000',
                      '-e', 'STORM_RATE=20', '-e', 'STORM_VUS=50', '-e', 'STORM_DURATION=60s',
                      'k6', 'run', f'--summary-export=/results/{summary_name}', '/scripts/storm.js']
(root/'k6/results').mkdir(exist_ok=True)
print(f'{args.stage}/{args.mode}: ' + ('storm 60 с при 20 итерациях/с' if args.control else '10 с прогрев + 60 с измерение при 20 сессиях/с'), flush=True)
with (out/'k6.txt').open('w') as f:
    load = subprocess.Popen(k6cmd, env=env, stdout=f, stderr=subprocess.STDOUT)
    # Профиль снимается в измерительной фазе, одинаковое окно во всех вариантах.
    time.sleep(23)
    profile_code = run(['curl', '-fsS', '--max-time', '30', 'http://localhost:8080/debug/pprof/profile?seconds=20', '-o', str(out/'cpu.pprof')], 'profile-download.txt', check=False)
    if profile_code == 0:
        run(['go', 'tool', 'pprof', '-top', '-nodecount=30', str(out/'cpu.pprof')], 'cpu-top.txt')
        run(['go', 'tool', 'pprof', '-top', '-cum', '-nodecount=30', str(out/'cpu.pprof')], 'cpu-cum.txt')
    code = load.wait()
(out/'summary.json').write_bytes((root/'k6/results'/summary_name).read_bytes())
print(f'{args.stage}/{args.mode}: k6 exit={code}, собираю SQL и инварианты', flush=True)
sql("""SELECT calls,round(total_exec_time::numeric,2) AS total_ms,round(mean_exec_time::numeric,4) AS mean_ms,rows,query
FROM pg_stat_statements WHERE query NOT LIKE '%pg_stat_statements%' AND query NOT LIKE '%pg_stat_activity%'
ORDER BY total_exec_time DESC LIMIT 30;""", 'sql-top.txt')
sql("""COPY (SELECT calls,total_exec_time,mean_exec_time,rows,query FROM pg_stat_statements
WHERE query NOT LIKE '%pg_stat_statements%' ORDER BY total_exec_time DESC) TO STDOUT WITH CSV HEADER""", 'sql.csv')
sql("""EXPLAIN (ANALYZE, BUFFERS) SELECT seat_id FROM holds
WHERE event_id='10000000-0000-4000-8000-000000000001' AND seat_id=ANY(ARRAY(SELECT id FROM seats WHERE sector_id='30000000-0000-4000-8000-0000000003e9')) AND status IN ('active','confirmed');""", 'explain-taken.txt')
# Ждём очередь проекции и асинхронные уведомления, без каких-либо repair-команд.
for _ in range(30):
    metrics = get('http://localhost:8080/metrics').decode()
    depth = [float(line.split()[-1]) for line in metrics.splitlines() if line.startswith('eventbus_queue_depth')]
    if depth and all(n == 0 for n in depth):
        time.sleep(3)
        break
    time.sleep(1)
inv = run(compose + ['--profile', 'tools', 'run', '--rm', '--no-deps', 'invariants'], 'invariants.txt', check=False)
(out/'metrics-after.txt').write_bytes(get('http://localhost:8080/metrics'))
run(compose + ['logs', '--no-color', '--no-log-prefix', 'soldout'], 'soldout.log')
# Находим самый медленный из найденных трейсов новой ручки, сохраняя полный ответ поиска.
time.sleep(5)
query = urllib.parse.urlencode({'q':'{ name = "POST /v1/holds/group" }', 'start':started, 'end':int(time.time()), 'limit':1500})
search = get('http://localhost:3200/api/search?'+query)
(out/'trace-search.json').write_bytes(search)
traces = json.loads(search).get('traces', [])
if traces:
    slow = max(traces, key=lambda t:t.get('durationMs',0))
    (out/'slow-trace.json').write_bytes(get('http://localhost:3200/api/v2/traces/'+slow['traceID']))
else:
    print('ВНИМАНИЕ: Tempo пока не вернул трейсы', flush=True)
result = {'stage':args.stage,'mode':args.mode,'rate':20,'seconds':60,'seed':None if args.control else 101,'scenario':'storm' if args.control else 'v3','profile_exit':profile_code,'k6_exit':code,'invariants_exit':inv,'trace_count':len(traces)}
(out/'result.json').write_text(json.dumps(result,indent=2)+'\n')
print(json.dumps(result), flush=True)

if code or inv or profile_code:
    raise SystemExit(1)
