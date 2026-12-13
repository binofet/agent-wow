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


class Policy:
    def __init__(self, path, name, press="recorded-rate"):
        checkpoint = torch.load(path, map_location="cpu", weights_only=False)
        if checkpoint["self_names"] != features.SELF_NAMES or checkpoint["unit_names"] != features.UNIT_NAMES or checkpoint["max_units"] != features.MAX_UNITS:
            raise SystemExit("the checkpoint was trained with different features than this code computes")
        self.buttons = checkpoint["buttons"]
        self.model = ButtonTarget(features.SELF_WIDTH, features.UNIT_WIDTH, len(self.buttons))
        self.model.load_state_dict(checkpoint["state"])
        self.model.eval()
        self.source = "nn:" + name
        # "recorded-rate" presses when the press probability passes the
        # threshold that made the model press as often as the recording did on
        # its training rows; "likely" presses only when a press is the single
        # most likely outcome, which at one press per hundred ticks is rare.
        self.threshold = checkpoint.get("press_threshold") if press == "recorded-rate" else None

    def act(self, observation):
        example = features.encode(observation)
        with torch.no_grad():
            logits, targets = self.model(torch.tensor([example["self"]]), torch.tensor([example["units"]]), torch.tensor([example["mask"]], dtype=torch.float32))
        choice = int(logits.argmax(-1))
        if self.threshold is not None:
            pressing = float(1 - torch.softmax(logits, -1)[0, 0]) >= self.threshold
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
            return {"button": {"kind": "spell", "id": int(label[6:])}, "target": target, "move": {"intent": {"kind": "keep"}}}
        if label in ("attack", "stop_attack"):
            return {"button": {"kind": label}, "target": target if label == "attack" else {"kind": "keep"}, "move": {"intent": {"kind": "keep"}}}
        return None


def handler(policy):
    class Handler(socketserver.StreamRequestHandler):
        def handle(self):
            for line in self.rfile:
                message = json.loads(line)
                if message.get("t") == "hello":
                    if message.get("protocol") != "policy-act-v1":
                        return
                    reply = {"t": "ready", "source": policy.source}
                elif message.get("t") == "obs":
                    reply = {"t": "act", "tick": message["tick"], "act": policy.act(message["obs"])}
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
    parser.add_argument("--press", choices=["recorded-rate", "likely"], default="recorded-rate", help="when to press; see Policy")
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
