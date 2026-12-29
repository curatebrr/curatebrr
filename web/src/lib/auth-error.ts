export class AuthRequestError extends Error {
  readonly status: number

  constructor(status: number, message = "Sign-in request failed") {
    super(message)
    this.status = status
  }
}

export function isUnauthorized(error: unknown) {
  return error instanceof AuthRequestError && error.status === 401
}
