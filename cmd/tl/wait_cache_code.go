package main

// waitCacheCode — sha256 исходников, от которых зависит запись кэша tl --wait: пакеты модуля из go list -deps
// ./cmd/tl (без тестов) и версии внешних модулей. Пишет и сверяет TestWaitCacheCodeMatchesSources.
const waitCacheCode = "6bfd7af6a71bb10f10fa6b10537a6d0a05c903aa7bbc137a4d1a1b6a04a61be0"
