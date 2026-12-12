"""Помощник тестов сверки kinds с установкой Strata (TestU4MatchesInstall, TestU9MatchesInstall).

Запуск: <папка>\\terminal\\current\\python\\python.exe -I -B strata_ref.py <terminal\\current>
Случаи — JSON на стандартный вход, ответ — одна строка JSON на стандартный выход. Помощник только читает код
установки: -I не читает PYTHONPATH (поэтому terminal\\current добавляется в sys.path здесь), -B не пишет __pycache__.
Сервер и движок не запускаются: ответ движка на --info (qwen4_kind.probe) подменён ответом с mtp=1.

Вход: {"split": [args...], "merge": [{"args": [...], "user_args": [...], "args_written": [...]}...],
       "cards": [cfg...], "extra": [cfg...], "mtp_ready": [args...]}
Выход: {"split": [args...], "merge": [args...], "cards": [{"engine": str|None, "encoder": str|None}...],
        "extra": [args...]}
"""
import contextlib
import io
import json
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])

with contextlib.redirect_stdout(io.StringIO()):  # модули сервера могут печатать при импорте
    from serve import qwen4_kind, server
    from serve.server_parts import http_api
    from strata_control import drafting, user_args

CARD_VARS = ("CUDA_VISIBLE_DEVICES", "HIP_VISIBLE_DEVICES")


def split(args):
    cfg = {"args": list(args)}
    http_api.split_joined_args(cfg)
    return cfg["args"]


def merge(case):
    # как server.engine_args: сначала split_joined_args (только "args"), затем capture и merge
    cfg = dict(case)
    http_api.split_joined_args(cfg)
    args = list(cfg["args"])
    mine = user_args.capture(cfg)
    if mine:
        args = user_args.merge(args, mine)
    return args


def cards(cfg):
    # ветви выбора карт child_env (без окружения хоста), затем vision_env кодировщика
    env = {}
    if cfg.get("backend") == "sycl":
        pass
    elif server.hip_visible(cfg) and cfg.get("backend") == "hip":
        env["HIP_VISIBLE_DEVICES"] = ",".join(str(i) for i in server.hip_visible(cfg))
    elif server.gpu_list(cfg):
        env["CUDA_DEVICE_ORDER"] = "PCI_BUS_ID"
        env["CUDA_VISIBLE_DEVICES"] = ",".join(str(i) for i in server.ordered_gpus(cfg))
    var = "HIP_VISIBLE_DEVICES" if cfg.get("backend") == "hip" else "CUDA_VISIBLE_DEVICES"
    enc = server.vision_env(cfg, env, archs={})
    return {"engine": env.get(var), "encoder": enc.get(var)}


def extra(cfg):
    qwen4_kind.probe = lambda *a, **k: {"mtp": "1", "images": "1"}
    return qwen4_kind.extra_args(cfg, list(cfg["args"]), "strata.exe", announce=False)


def main():
    req = json.loads(sys.stdin.buffer.read().decode("utf-8"))  # не кодировка консоли
    out = {}
    with contextlib.redirect_stdout(io.StringIO()):
        out["split"] = [split(a) for a in req.get("split", [])]
        out["merge"] = [merge(c) for c in req.get("merge", [])]
        out["cards"] = [cards(c) for c in req.get("cards", [])]
        out["extra"] = [extra(c) for c in req.get("extra", [])]
        out["mtp_ready"] = [drafting.mtp_ready(a) for a in req.get("mtp_ready", [])]
    sys.stdout.write(json.dumps(out) + "\n")


main()
