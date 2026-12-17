"""Serve a trained button/target model on the policy socket (policy-act-v1).

    python3 dev/policy_train/serve_bc.py --model <dir>/model.pt --listen unix:/run/bc.sock

The harness attaches with `char play --policy-act <address>`; shadow mode is
its default, where this model's actions are recorded and never sent. The
protocol is docs/policy-interface.md section 9.2. One thread per body.
"""
import argparse
import json
import os
import socketserver
import stat
import sys

import torch

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import features  # noqa: E402
from model import ButtonTarget  # noqa: E402

KEEP = {"button": {"kind": "none"}, "target": {"kind": "keep"}, "move": {"intent": {"kind": "keep"}}}


def family_rank(observation, family):
    """Resolve the highest learned rank in this tick's complete book.

    Readiness, cooldowns and affordability never select or suppress a rank.
    Ambiguous or missing identity means abstention, never a guessed spell ID.
    """
    if (observation.get("known") or {}).get("spellbook") != "full":
        return None
    ranks = {}
    for spell in observation.get("spells") or ():
        ext = spell.get("ext") or {}
        if ext.get("familyId") != family:
            continue
        rank, sid = ext.get("rank"), spell.get("id")
        if not isinstance(rank, int) or rank <= 0 or not isinstance(sid, int) or sid <= 0:
            return None
        ranks.setdefault(rank, set()).add(sid)
    highest = ranks[max(ranks)] if ranks else set()
    return next(iter(highest)) if len(highest) == 1 else None


class Policy:
    """One loaded checkpoint, shared by every connection. It keeps no state
    of its own between ticks; each connection brings its History."""

    def __init__(self, path, name, press="spaced"):
        with open(os.path.splitext(path)[0] + ".json") as described:
            about = json.load(described)
        self.auras = about["auras"]
        if (about.get("format") != "policy-train-bc-2" or about["self_names"] != features.SELF_NAMES or about["unit_names"] != features.unit_names(self.auras)
                or about["max_units"] != features.MAX_UNITS or about["history_ticks"] != features.HISTORY_TICKS):
            raise SystemExit("the checkpoint was trained with different features than this code computes")
        self.buttons = about["buttons"]
        self.spell_key = about.get("spell_key", "id")
        if self.spell_key not in ("family", "id"):
            raise SystemExit("unsupported checkpoint spell_key")
        # Early experimental family checkpoints omitted spell_key. Refuse
        # clearly identified ones rather than interpreting family IDs as ranks.
        metrics = os.path.join(os.path.dirname(path), "metrics.json")
        if "spell_key" not in about and os.path.isfile(metrics):
            with open(metrics) as f:
                if json.load(f).get("spell_key") == "family":
                    raise SystemExit("family checkpoint missing spell_key; re-export model.json")
        self.model = ButtonTarget(features.SELF_WIDTH, len(about["unit_names"]), len(self.buttons), about["hidden"])
        # Tensors only: nothing in the file is executed on load.
        self.model.load_state_dict(torch.load(path, map_location="cpu", weights_only=True))
        self.model.eval()
        self.source = "nn:" + name
        # When to press:
        #   spaced         past the checkpoint's spaced threshold, and not
        #                  within press_wait_ticks of this connection's last
        #                  press: a body presses once and is then busy
        #   recorded-rate  past the threshold at which the model pressed as
        #                  often as the recording did, every tick on its own
        #   likely         only when a press is the single most likely
        #                  outcome, which at one press per hundred ticks is rare
        self.threshold, self.wait = None, 0
        if press == "spaced":
            self.threshold, self.wait = about["press_spaced_threshold"], about["press_wait_ticks"]
        elif press == "recorded-rate":
            self.threshold = about["press_threshold"]

    def act(self, observation, history):
        example = features.encode(observation, self.auras, history)
        with torch.no_grad():
            logits, targets = self.model(torch.tensor([example["self"]]), torch.tensor([example["units"]]), torch.tensor([example["mask"]], dtype=torch.float32))
        choice = int(logits.argmax(-1))
        if self.threshold is not None:
            pressing = float(1 - torch.softmax(logits, -1)[0, 0]) >= self.threshold
            tick = observation.get("tick", 0)
            if pressing and self.wait:
                last = getattr(history, "pressed", None)
                if last is not None and 0 <= tick - last <= self.wait:
                    pressing = False
            choice = int(logits[0, 1:].argmax(-1)) + 1 if pressing else 0
            if pressing:
                # The target head is conditioned on the button actually chosen.
                state, encoded = self.model.encode(torch.tensor([example["self"]]), torch.tensor([example["units"]]), torch.tensor([example["mask"]], dtype=torch.float32))
                targets = self.model.target_logits(state, encoded, torch.tensor([example["mask"]], dtype=torch.float32), torch.tensor([choice]))
        label = self.buttons[choice]
        if label == "none":
            return KEEP
        if label == "other":
            return None  # a press this model has no class for: abstain
        slot = example["slots"][int(targets.argmax(-1))]
        target = {"kind": "self"} if slot == 0 else {"kind": "unit", "slot": slot}
        if label.startswith("spell:"):
            sid = int(label[6:])
            if self.spell_key == "family":
                sid = family_rank(observation, sid)
                if sid is None:
                    return None
            if self.wait:
                history.pressed = tick
            return {"button": {"kind": "spell", "id": sid}, "target": target, "move": {"intent": {"kind": "keep"}}}
        if label in ("attack", "stop_attack"):
            if self.wait:
                history.pressed = tick
            return {"button": {"kind": label}, "target": target if label == "attack" else {"kind": "keep"}, "move": {"intent": {"kind": "keep"}}}
        return None


def handler(policy):
    class Handler(socketserver.StreamRequestHandler):
        def handle(self):
            history = features.History()  # one episode per connection
            for line in self.rfile:
                message = json.loads(line)
                if message.get("t") == "hello":
                    if message.get("protocol") != "policy-act-v1":
                        return
                    reply = {"t": "ready", "source": policy.source}
                elif message.get("t") == "obs":
                    reply = {"t": "act", "tick": message["tick"], "act": policy.act(message["obs"], history)}
                else:
                    continue
                self.wfile.write((json.dumps(reply) + "\n").encode())
                self.wfile.flush()
    return Handler


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


class TCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    daemon_threads, allow_reuse_address = True, True


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--model", required=True)
    parser.add_argument("--listen", required=True, help="unix:/path or host:port (loopback)")
    parser.add_argument("--press", choices=["spaced", "recorded-rate", "likely"], default="spaced", help="when to press; see Policy")
    parser.add_argument("--name", help="checkpoint name for the row source label; default is the model directory's name")
    args = parser.parse_args()
    torch.set_num_threads(1)
    policy = Policy(args.model, args.name or os.path.basename(os.path.dirname(os.path.abspath(args.model))), args.press)
    if args.listen.startswith("unix:"):
        path = args.listen[5:]
        if os.path.exists(path):
            if not stat.S_ISSOCK(os.stat(path).st_mode):
                raise SystemExit("%s exists and is not a socket" % path)
            os.unlink(path)  # a stale socket from an earlier run
        server = UnixServer(path, handler(policy))
    else:
        host, port = args.listen.rsplit(":", 1)
        server = TCPServer((host, int(port)), handler(policy))
    print("serving %s on %s" % (policy.source, args.listen), flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
