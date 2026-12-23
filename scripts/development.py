"""同一开发配置的 API 和内容进程。status 只读，start 只托管本次启动的进程。"""
import argparse
import fcntl
import http.client
import json
from pathlib import Path
import shlex
import signal
import subprocess
import sys
import time

import manage
import yaml_settings as settings


def processes(path, listing):
    result = {'run': [], 'worker': []}
    for line in listing.splitlines():
        try:
            pid, command = line.strip().split(None, 1)
            program, *args = shlex.split(command)
        except ValueError:
            continue
        flags = {}
        while args:
            key, _, value = args.pop(0).lstrip('-').partition('=')
            if key in ('check', 'check-config', 'dev-status', 'recover'):
                break
            if key in ('kind', 'config'):
                flags[key] = value or (args.pop(0) if args else '')
        else:
            if not flags.get('config') or Path(flags['config']).resolve() != path:
                continue
            if Path(program).name == 'worker' and flags.get('kind') == 'content':
                result['worker'].append(pid)
            elif Path(program).name == 'server' and not flags.get('kind'):
                result['run'].append(pid)
    return result


def running(path):
    listing = subprocess.check_output(['ps', '-axww', '-o', 'pid=,command='], text=True)
    return processes(path, listing)


def backlog(path):
    argv = manage.command('worker', path, 'content') + ['-dev-status']
    data = json.loads(subprocess.check_output(argv, timeout=15, env=settings.process_environment()))
    print(f"开发库 {data['Database']!r}，启用活动 {data['Enabled']}，收集中 {data['Collecting']}。"
          f"最近审核消费回执 {data['LastScan'] or '无记录'}。", flush=True)
    rows = {row['Kind']: row for row in data['Queue'] or []}
    if 'wish_review' not in rows:
        print('wish_review 待处理 0')
    for kind, row in rows.items():
        print(f"{kind!r} 待处理 {row['Waiting']}，最老等待 {row['Oldest']} 秒，异常 {row['Attention']}", flush=True)
    review = rows.get('wish_review')
    if review and (review['Oldest'] >= 300 or review['Attention']):
        print('审核处理延迟，请检查重试与异常工作项。', file=sys.stderr)
        return False
    return True


def ready(address):
    conn = http.client.HTTPConnection(address, timeout=2)
    try:
        conn.request('GET', '/readyz')
        return conn.getresponse().status == 200
    except (OSError, http.client.HTTPException):
        return False
    finally:
        conn.close()


def healthy(found, address):
    ok = True
    for key, name in [('run', 'API'), ('worker', '内容审核')]:
        if len(found[key]) != 1:
            print(f"{name}不可用或存在重复进程，同配置进程数 {len(found[key])}", file=sys.stderr)
            ok = False
    if not ready(address):
        print('API 尚未就绪。', file=sys.stderr)
        ok = False
    return ok


def launch(action, path):
    argv = [sys.executable, 'scripts/manage.py', action, '--config', str(path), '--kind', 'content']
    return subprocess.Popen(argv, env=settings.process_environment())


def supervise(path, address, children):
    found = running(path)
    backlog(path)
    if any(len(ids) > 1 for ids in found.values()):
        raise RuntimeError('同配置存在重复进程，请核对。')
    if not found['run']:
        if ready(address):
            raise RuntimeError('监听地址已有其他 API，无法确认其开发配置。')
        children.append(launch('run', path))
    for _ in range(60):
        if ready(address):
            break
        if any(p.poll() is not None for p in children):
            raise RuntimeError('API 启动失败。')
        time.sleep(.25)
    else:
        raise RuntimeError('API 就绪超时。')
    # API 已就绪后复查，避免并发启动第二个消费者。
    if not running(path)['worker']:
        children.append(launch('worker', path))
    time.sleep(1)
    while True:
        if any(p.poll() is not None for p in children) or not healthy(running(path), address):
            raise RuntimeError('API 或内容审核不可用，请核对启动日志。')
        backlog(path)
        if not children:
            print('同配置进程已在运行，不重复启动。')
            return
        for _ in range(30):
            if any(p.poll() is not None for p in children):
                raise RuntimeError('API 或内容审核进程已退出。')
            time.sleep(1)


def stop(*_):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=('status', 'start'))
    parser.add_argument('--config', type=Path, required=True)
    args = parser.parse_args()
    path = args.config.resolve()
    config = settings.layers(path)
    if config['environment'] != 'development':
        raise RuntimeError('仅允许开发环境。')
    address = config['server']['address']
    if args.action == 'status':
        ok = healthy(running(path), address)
        return 0 if backlog(path) and ok else 1
    signal.signal(signal.SIGTERM, stop)
    children = []
    # 针对同一配置文件互斥，不写入配置或创建带凭据的辅助文件。
    with path.open('rb') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            supervise(path, address, children)
        finally:
            for child in reversed(children):
                if child.poll() is None:
                    child.terminate()
            for child in children:
                child.wait(timeout=30)
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        pass
    except BlockingIOError:
        sys.exit('同一开发配置已有启动入口，请使用 make dev-status。')
    except RuntimeError as error:
        sys.exit(str(error))
    except (KeyError, ValueError, OSError, subprocess.SubprocessError):
        sys.exit('开发检查失败，请核对构建产物、进程权限、开发配置和数据库连接。')
