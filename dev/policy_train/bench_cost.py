"""What one decision of a trained checkpoint costs, stage by stage.

    python3 dev/policy_train/bench_cost.py --model <dir>/model.pt --rows <recordings root> [--device cuda:0]

Replays recorded observations and times each stage a policy server goes
through: parsing the observation message, computing features, building tensors, the
forward pass, and writing the reply. The forward pass is timed at several batch
sizes, as one shared server answering that many bodies in one pass would run
it. With --socket it also times whole round trips through serve_bc.py over a
Unix socket, one body at a time.

All times are per decision. One CPU thread unless --threads says otherwise.
"""
import argparse
import json
import os
import socket
import statistics
import subprocess
import sys
import tempfile
import time

import torch

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import features  # noqa: E402
import rows as rowfile  # noqa: E402
from model import ButtonTarget  # noqa: E402


def timed(function, repeat):
    samples = []
    for _ in range(repeat):
        started = time.perf_counter()
        function()
        samples.append(time.perf_counter() - started)
    return samples


def summary(samples, per=1):
    ordered = sorted(s / per * 1e6 for s in samples)
    return {"median_us": round(statistics.median(ordered), 1), "p99_us": round(ordered[int(0.99 * (len(ordered) - 1))], 1)}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--model", required=True)
    parser.add_argument("--rows", required=True)
    parser.add_argument("--device", default="cpu")
    parser.add_argument("--threads", type=int, default=1)
    parser.add_argument("--sample", type=int, default=2048)
    parser.add_argument("--socket", action="store_true", help="also time round trips through serve_bc.py")
    args = parser.parse_args()
    torch.set_num_threads(args.threads)
    with open(os.path.splitext(args.model)[0] + ".json") as described:
        about = json.load(described)
    model = ButtonTarget(features.SELF_WIDTH, len(about["unit_names"]), len(about["buttons"]), about["hidden"])
    model.load_state_dict(torch.load(args.model, map_location="cpu", weights_only=True))
    device = torch.device(args.device)
    model.eval().to(device)

    observations = []
    for row in rowfile.rows(args.rows):
        observations.append(row["obs"])
        if len(observations) >= args.sample:
            break
    messages = [json.dumps({"t": "obs", "episode": "e", "tick": i, "obs": obs}) for i, obs in enumerate(observations)]
    result = {"device": args.device, "threads": args.threads, "observations": len(observations),
              "message_bytes_median": int(statistics.median(len(m) for m in messages)),
              "units_in_view_median": int(statistics.median(len(o.get("units") or []) for o in observations)),
              "parameters": sum(p.numel() for p in model.parameters())}

    parsed = []
    result["parse_message"] = summary(timed(lambda: parsed.append([json.loads(m) for m in messages]), 5), len(messages))
    history = features.History()
    encoded = []
    result["features"] = summary(timed(lambda: encoded.append([features.encode(o, about["auras"], history) for o in observations]), 5), len(observations))
    examples = encoded[0]
    reply = {"t": "act", "tick": 1, "act": {"button": {"kind": "spell", "id": 10916}, "target": {"kind": "unit", "slot": 3}, "move": {"intent": {"kind": "keep"}}}}
    result["write_reply"] = summary(timed(lambda: [json.dumps(reply) for _ in range(1000)], 5), 1000)

    def tensors(batch):
        part = examples[:batch]
        return (torch.tensor([e["self"] for e in part], device=device), torch.tensor([e["units"] for e in part], device=device),
                torch.tensor([e["mask"] for e in part], dtype=torch.float32, device=device))

    def forward(own, units, mask):
        with torch.no_grad():
            logits, targets = model(own, units, mask)
            # Bringing the choices back to the CPU waits for the GPU to finish.
            return logits.argmax(-1).cpu(), targets.argmax(-1).cpu()

    result["to_tensors"], result["forward"] = {}, {}
    for batch in (1, 8, 32, 128, 512):
        ready = tensors(batch)
        forward(*ready)  # warm up
        repeat = 200 if batch <= 32 else 50
        result["to_tensors"][str(batch)] = {"per_decision_us": summary(timed(lambda: tensors(batch), repeat), batch)["median_us"]}
        samples = timed(lambda: forward(*ready), repeat)
        per, whole = summary(samples, batch), summary(samples)
        result["forward"][str(batch)] = {"per_decision_us": per["median_us"], "per_decision_p99_us": per["p99_us"],
                                         "whole_pass_ms": round(whole["median_us"] / 1000, 3), "whole_pass_p99_ms": round(whole["p99_us"] / 1000, 3)}

    if args.socket:
        work = tempfile.mkdtemp()
        path = os.path.join(work, "bench.sock")
        server = subprocess.Popen([sys.executable, "-B", os.path.join(os.path.dirname(os.path.abspath(__file__)), "serve_bc.py"),
                                   "--model", args.model, "--listen", "unix:" + path], stdout=subprocess.DEVNULL)
        try:
            for _ in range(200):
                if os.path.exists(path):
                    break
                time.sleep(0.05)
            client = socket.socket(socket.AF_UNIX)
            client.connect(path)
            stream = client.makefile("rwb")
            stream.write(b'{"t":"hello","protocol":"policy-act-v1"}\n')
            stream.flush()
            stream.readline()
            trips = []
            for message in messages:
                started = time.perf_counter()
                stream.write(message.encode() + b"\n")
                stream.flush()
                stream.readline()
                trips.append(time.perf_counter() - started)
            result["socket_round_trip"] = summary(trips[20:])
        finally:
            server.terminate()
    print(json.dumps(result, indent=1))


if __name__ == "__main__":
    main()
