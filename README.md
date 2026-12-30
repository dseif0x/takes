# takes

A small studio in front of [ComfyUI](https://github.com/comfyanonymous/ComfyUI) for making short videos of
recurring characters with MiniMax H3 (reference-to-video with sound). ComfyUI does the work; takes is where
you set a scene up, queue takes of it and find them again.

- **Cast**: characters, outfits and voices, each with its reference pictures or audio.
- **Scene builder**: pick who is in the scene, what they wear and how they sound, and describe what happens.
  takes puts the cast in front of your text and cites the reference files (`<Picture 1>`, `<Audio 1>`) in the
  order it attaches them. The page shows the prompt exactly as the model gets it.
- **Queue**: order any number of takes with different seeds and leave. Takes are made one after the other and
  survive restarts of takes and of ComfyUI.
- **Library**: every clip remembers who is in it, what they wore, its prompt, settings and seed, and the take
  it came from. Search by words, filter by character, outfit, voice or rating; mark keepers and rejects.
- **Comparisons**: run the same seeds with a second settings preset and look at the results side by side.
- **Playbook**: notes on what worked. Verdicts of comparisons go there with one click.
- **Rework**: one click makes a finished take twice the size, smoother (48 fps) or colour graded.
- **MCP**: `POST /mcp` offers the same to an assistant: build the cast (also from picture and audio URLs), read
  the playbook, preview a prompt, queue takes, list, rate and rework results.

One Go binary with the page built in, SQLite for the data. No login of its own: put it behind something that
has one.

## What ComfyUI needs

ComfyUI 0.35 or newer (MiniMax H3 nodes and "Model Sparse Attention"), with these files in its model folders:
a MiniMax H3 reference-to-video checkpoint in `diffusion_models`, the H3 text encoder in `text_encoders`, the H3
video and audio VAE in `vae`, and optionally a turbo LoRA in `loras`. The official files are at
[Comfy-Org/MiniMax-H3](https://huggingface.co/Comfy-Org/MiniMax-H3). The presets that takes starts with name
files you may not have; change them under Settings, which lists what your ComfyUI offers.

## Run

```sh
docker run -p 8080:8080 -v takes:/data -e COMFY_URL=http://comfyui:8188 ghcr.io/dseif0x/takes
```

| Variable | Default | |
|---|---|---|
| `COMFY_URL` | `http://127.0.0.1:8188` | ComfyUI's address |
| `COMFY_WAKE_URL` | | Fetched before work and once a minute during it. For ComfyUI that is scaled to zero, e.g. Sablier's blocking strategy. |
| `DATA_DIR` | `/data` | The database |
| `MEDIA_DIR` | `DATA_DIR` | Reference files and clips (may be a slower, larger disk) |
| `COMFY_OUTPUT_DIR` | | ComfyUI's output folder, if mounted: its copy of a clip is removed once takes has fetched it, so each clip is stored once |
| `COMFY_INPUT_DIR` | | ComfyUI's input folder, if mounted: its copies of references and source clips are removed likewise |
| `MCP_TOKEN` | | Bearer token `/mcp` asks for; empty leaves it open |
| `H3_TEXT_ENCODER`, `H3_VIDEO_VAE`, `H3_AUDIO_VAE` | the official file names | |
| `H3_LATENT_UPSCALER` | `minimax_h3_latent_upscaler_3d_v1_bf16.safetensors` | latent upscale model for rework |
| `POST_INTERPOLATION_MODEL` | `rife_v4.26.safetensors` | frame interpolation model for rework |
| `PORT` | `8080` | |

## Rework

A finished take can go through a second pass that makes a new take next to it:

- **1.5× or 2× the size**: the take is made again with the same seed, then MiniMax H3's latent upscaler and the
  last quarter of the sampling steps run at the new size. That adds real detail (an image upscaler only
  sharpens); small details can shift. Needs `models/latent_upscale_models/minimax_h3_latent_upscaler_3d_v1_bf16.safetensors`
  and a ComfyUI that has the `MiniMaxH3LatentUpscaleWithModel` node (0.50 has it). On a 12 GB card a 5 second
  768×1040 clip takes about 1.5 minutes more at 1.5× and under 3 more at 2×.
- **Twice the frames** (24 to 48 a second, RIFE; model file in `models/frame_interpolation`).
- **A mild colour grade** (contrast and sharpening).

## Not in it (yet)

Face repair, and HDR output (ComfyUI can write it, but as 10-bit H.264 that phones do not play).

## Develop

```sh
go test ./...
COMFY_URL=http://localhost:8188 go run .
```
