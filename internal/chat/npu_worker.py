import contextlib
import json
import sys

output = sys.stdout


def emit(**event):
    print("hoshi-npu " + json.dumps(event, ensure_ascii=True), file=output, flush=True)


def stream(text):
    emit(text=text)
    return genai.StreamingStatus.RUNNING


with contextlib.redirect_stdout(sys.stderr):
    try:
        import openvino as ov
        import openvino_genai as genai
    except (ImportError, OSError):
        emit(error="runtime")
        sys.exit(1)

    try:
        devices = ov.Core().available_devices
        if not any(device == "NPU" or device.startswith("NPU.") for device in devices):
            raise RuntimeError("NPU is unavailable")
    except Exception:
        emit(error="device")
        sys.exit(1)

    try:
        pipeline = genai.LLMPipeline(sys.argv[1], "NPU")
    except Exception:
        emit(error="model")
        sys.exit(1)

    try:
        request = json.load(sys.stdin)
        history = genai.ChatHistory()
        for message in request["messages"]:
            history.append(message)
        config = pipeline.get_generation_config()
        limit = request.get("max_output", 0)
        if limit:
            config.max_new_tokens = limit
        if request["stream"]:
            result = pipeline.generate(history, config, stream)
        else:
            result = pipeline.generate(history, config)
        if not request["stream"]:
            emit(text=result.texts[0])
        metrics = result.perf_metrics
        input_tokens = metrics.get_num_input_tokens()
        output_tokens = metrics.get_num_generated_tokens()
        emit(done=True, input_tokens=input_tokens, output_tokens=output_tokens,
             truncated=bool(limit and output_tokens >= limit))
    except Exception:
        emit(error="generation")
        sys.exit(1)
