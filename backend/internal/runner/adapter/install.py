import os
import subprocess
import sys

sys.path.insert(0, "/input")
import afr_sdk as sdk

cmd = [sys.executable, "-IBm", "pip", "--isolated", "install", "--no-cache-dir",
       "--disable-pip-version-check", "--no-index", "--only-binary=:all:",
       "--find-links=/input", "--target=/site", "--require-hashes", "--no-compile",
       "-r", "/input/requirements.txt"]
status = subprocess.run(cmd).returncode
# The enclosing attempt directory is private. Allow the host owner to remove
# the install tree even when container and host use different UIDs.
for directory, _, _ in os.walk("/site"):
    if directory != "/site":
        os.chmod(directory, 0o777)
if status:
    sdk.send(error_code="build_failed")
else:
    sdk.send(payload=True)
