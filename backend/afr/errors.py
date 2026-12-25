class Problem(Exception):
    def __init__(self, status: int, code: str, message: str, **details):
        super().__init__(code)
        self.status = status
        self.code = code
        self.message = message
        self.details = details
