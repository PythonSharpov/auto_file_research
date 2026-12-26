import inspect
import json
import sys

sys.path.insert(0, "/input")
import afr_sdk as sdk

SAMPLE = "/input/sample"


def main():
    with open("/input/input.json", "rb") as f:
        req = json.load(f)
    sdk.used = req["used"]
    kind = req["kind"]
    if kind == "yara":
        from rules import match
        return match(req, SAMPLE)
    if kind in ("zip", "zip_recursive"):
        from unpack import unpack
        try:
            value = unpack(SAMPLE, kind == "zip_recursive")
        except sdk.Limit:
            raise
        except Exception:
            return sdk.send(error_code="invalid_zip")
    else:
        scope = {"__name__": "afr_module"}
        try:
            exec(compile(req["source"], "module.py", "exec"), scope)
            if not callable(scope.get("run")):
                return sdk.send(error_code="missing_run")
            if "metadata" not in req:
                try:
                    inspect.signature(scope["run"]).bind(SAMPLE, {}, [])
                except (TypeError, ValueError):
                    return sdk.send(error_code="invalid_signature")
                if inspect.iscoroutinefunction(scope["run"]) or inspect.isgeneratorfunction(scope["run"]):
                    return sdk.send(error_code="invalid_signature")
                return sdk.send(payload=True)
            metadata = req["metadata"]
            if "original" in req:
                metadata.update(original=req["original"], conditions=req.get("conditions", []),
                                params=req.get("params", {}))
            value = scope["run"](SAMPLE, metadata, req["previous_results"] or [])
        except SyntaxError as exc:
            return sdk.send(error_code="syntax_error", line=exc.lineno or 0)
        except (MemoryError, sdk.Limit):
            raise
        except Exception:
            return sdk.send(error_code="module_error")
    if kind == "condition":
        if type(value) is not bool and not (type(value) is str and value in req.get("routes", [])):
            return sdk.send(error_code="invalid_result")
        return sdk.send(payload=value)
    sdk.send(payload=sdk.batch(value))


try:
    main()
except MemoryError:
    sdk.send(error_code="memory_limit")
except sdk.BudgetLimit:
    sdk.send(error_code="budget_limit")
except sdk.Limit:
    sdk.send(error_code="output_limit")
except (ValueError, TypeError, RecursionError):
    sdk.send(error_code="invalid_result")
