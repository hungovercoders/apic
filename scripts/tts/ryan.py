#!/usr/bin/env python3
"""Speak one line of an episode's narration in Piper's Ryan voice.

A text-to-speech command for `task episodes:speak`: it reads the line on
its input and writes the clip to the path in OUT.

    PIPER_VOICE=~/voices/en-us-ryan-medium.onnx \\
      task episodes:speak TTS='python3 scripts/tts/ryan.py'

PIPER_VOICE is the voice's .onnx file, which must have its .onnx.json
beside it. PIPER is the piper program, when it is not on PATH.
docs/learn/_episode-template.md says where to get both.

Why not piper on its own: given a long sentence, Ryan rushes and
swallows words. So a line is spoken a clause at a time, split at
sentence ends and, once a sentence is long, at commas, colons and
semicolons, and the clips are joined with a short pause. A clause that
still comes out rushed is split again at a joining word.
"""
import os
import re
import subprocess
import sys
import tempfile
import wave

# A sentence longer than this many characters is spoken clause by clause.
LONG = 70
# A clip faster than this many characters a second is rushed.
FAST = 18.0
# Seconds of silence after a sentence, after a clause, and inside a
# clause that was split because it was rushed.
SENTENCE_GAP, CLAUSE_GAP, SPLIT_GAP = 0.40, 0.18, 0.06
# Words a rushed clause may be split before.
JOINING = {
    "and", "that", "which", "so", "because", "with", "to", "for", "or",
    "but", "then", "whichever", "whatever",
}


def piper():
    """The piper command and its environment, from PIPER and PIPER_VOICE."""
    voice = os.environ.get("PIPER_VOICE", "")
    if not voice:
        sys.exit("ryan.py: set PIPER_VOICE to the voice's .onnx file")
    program = os.environ.get("PIPER", "piper")
    env = dict(os.environ)
    # A piper unpacked from its release archive keeps its libraries
    # beside the program.
    if os.sep in program:
        beside = os.path.dirname(os.path.abspath(program))
        env["LD_LIBRARY_PATH"] = os.pathsep.join(
            p for p in (beside, env.get("LD_LIBRARY_PATH", "")) if p
        )
    command = [
        program, "--model", os.path.expanduser(voice),
        "--length_scale", "1.05", "--sentence_silence", "0",
    ]
    return command, env


def speak(text, command, env):
    """One piece of text as (wave parameters, frames)."""
    handle, path = tempfile.mkstemp(suffix=".wav")
    os.close(handle)
    try:
        subprocess.run(
            command + ["--output_file", path], input=text.encode(), env=env,
            check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        with wave.open(path) as clip:
            return clip.getparams(), clip.readframes(clip.getnframes())
    finally:
        os.unlink(path)


def seconds(params, frames):
    return len(frames) / (params.framerate * params.sampwidth * params.nchannels)


def clauses(sentence):
    """A long sentence's clauses; one of a word or two rides with its neighbour."""
    merged = []
    for clause in re.findall(r"[^,;:]+[,;:]?\s*", sentence):
        clause = clause.strip()
        if not clause:
            continue
        short = len(clause) < 18 or (merged and len(merged[-1]) < 18)
        if merged and short and len(merged[-1]) + len(clause) < LONG:
            merged[-1] += " " + clause
        else:
            merged.append(clause)
    return merged


def pieces(line):
    """The line as (text, seconds of silence after it), in speaking order."""
    out = []
    for sentence in re.findall(r"[^.!?]+[.!?]*\s*", line):
        sentence = sentence.strip()
        if not sentence:
            continue
        if len(sentence) <= LONG:
            out.append((sentence, SENTENCE_GAP))
            continue
        parts = clauses(sentence)
        out += [(part, CLAUSE_GAP) for part in parts[:-1]]
        out.append((parts[-1], SENTENCE_GAP))
    return out


def halves(text):
    """The text in two, at the joining word nearest its middle."""
    words = text.split()
    best = None
    for i in range(2, len(words) - 1):
        if words[i].lower() in JOINING:
            distance = abs(len(" ".join(words[:i])) - len(text) / 2)
            if best is None or distance < best[0]:
                best = (distance, i)
    i = best[1] if best else len(words) // 2
    return " ".join(words[:i]), " ".join(words[i:])


def render(text, gap, command, env, depth=0):
    """The text spoken, with gap seconds of silence after; split again if rushed."""
    params, frames = speak(text, command, env)
    rushed = len(text) / seconds(params, frames) > FAST
    if rushed and depth < 2 and len(text.split()) > 5:
        first, second = halves(text)
        params, a = render(first, SPLIT_GAP, command, env, depth + 1)
        _, b = render(second, gap, command, env, depth + 1)
        return params, a + b
    silence = b"\0" * (int(params.framerate * gap) * params.sampwidth * params.nchannels)
    return params, frames + silence


def main():
    out = os.environ.get("OUT", "")
    if not out:
        sys.exit("ryan.py: OUT is not set; run it through task episodes:speak")
    line = sys.stdin.read().strip()
    if not line:
        sys.exit("ryan.py: no line on the input")
    command, env = piper()
    params, audio = None, b""
    for text, gap in pieces(line):
        params, frames = render(text, gap, command, env)
        audio += frames
    with wave.open(out, "wb") as clip:
        clip.setparams(params)
        clip.writeframes(audio)


if __name__ == "__main__":
    main()
