"""The behaviour-cloning model: which button, and on which unit.

Small on purpose. Units are encoded one by one and pooled, so the model does
not depend on how many units are in view or on their order. The button head
reads the pooled state; the target head scores each candidate given the
button, so "heal" and "smite" can point at different units.
"""
import torch
from torch import nn


class ButtonTarget(nn.Module):
    def __init__(self, self_width, unit_width, buttons, hidden=128):
        super().__init__()
        self.unit = nn.Sequential(nn.Linear(unit_width, hidden), nn.ReLU(), nn.Linear(hidden, hidden), nn.ReLU())
        self.body = nn.Sequential(nn.Linear(self_width, hidden), nn.ReLU())
        self.trunk = nn.Sequential(nn.Linear(3 * hidden, hidden), nn.ReLU(), nn.Linear(hidden, hidden), nn.ReLU())
        self.button = nn.Linear(hidden, buttons)
        self.button_embedding = nn.Embedding(buttons, hidden)
        self.target = nn.Sequential(nn.Linear(3 * hidden, hidden), nn.ReLU(), nn.Linear(hidden, 1))

    def encode(self, own, units, mask):
        encoded = self.unit(units) * mask.unsqueeze(-1)
        count = mask.sum(1, keepdim=True).clamp(min=1)
        mean = encoded.sum(1) / count
        peak = (encoded + (mask.unsqueeze(-1) - 1) * 1e4).max(1).values
        state = self.trunk(torch.cat([self.body(own), mean, peak], -1))
        return state, encoded

    def target_logits(self, state, encoded, mask, button):
        context = torch.cat([state, self.button_embedding(button)], -1).unsqueeze(1).expand(-1, encoded.shape[1], -1)
        scores = self.target(torch.cat([encoded, context], -1)).squeeze(-1)
        return scores.masked_fill(mask == 0, -1e9)

    def forward(self, own, units, mask, button=None):
        """button: the true button while training; the predicted one when None."""
        state, encoded = self.encode(own, units, mask)
        logits = self.button(state)
        chosen = logits.argmax(-1) if button is None else button
        return logits, self.target_logits(state, encoded, mask, chosen)
