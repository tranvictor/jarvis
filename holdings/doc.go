// Package portfolio builds a one-wallet book from the Kyber Data API and
// the RPC nodes jarvis already has.
//
// Ways this can fail, and what the code does about each:
//
//   - Missing API key: the command stops before any call.
//   - Gateway 401, 404, 429, 503 or a non-zero envelope code: balances are
//     required, so the command stops and prints the status. A 429 waits
//     for Retry-After once.
//   - A cursor that repeats, or a book longer than 30 pages: pagination
//     stops. A short page is preferred to a loop.
//   - Token batch or market batch fails: the book still prints. Marks fall
//     back to the catalog price on the balance row, and a warning says so.
//     Unknown tokens are simply absent from the batch result.
//   - A catalog price of 0, a null settlement, or a missing sell side is
//     not a price. The row stays unpriced and out of the total.
//   - Buy and sell differ. The mark is the sell side. Settlement is next.
//     The balance row's price is last and labeled indicative. The price
//     column shows that mark's price to three digits after the dot, with
//     the decimal points in one column. The amount column uses that same
//     figure, so its dots share a column too. Under 0.001 the leading
//     zeros are a subscript count and three significant digits follow.
//     ▲ and ▼ on
//     value and price follow stats["24h"].priceChangePercent, the same
//     sign as the 24h column. A null percent has no arrow. A move under
//     0.05% is flat.
//   - No RPC node for a chain, a multicall miss, or a balanceOf revert:
//     that holding keeps the Kyber amount. The header names those chains.
//   - A chain read of zero replaces a stale Kyber amount.
//   - A catalog honeypot (isHoneypot, or the HONEYPOT reason) is dropped
//     after the token batch. It is not listed, not priced into the total,
//     and not quoted for an exit. HONEYPOT_UNCHECKED stays. The header
//     counts the ones removed. A failed token batch leaves them in.
//   - Exit tier is asked only for a holding at or above the exit minimum,
//     quoted into the chain native. The native holding itself has no tier.
//     A row that never calls the pair endpoint says ignored. A dash means
//     the call failed or the body had no tier. The tier string is stored
//     as returned. -x prints tier, score and venueCount for each quoted row.
//   - The socket sends no resume cursor. A dead connection (45s of silence,
//     a dropped heartbeat, a close) reconnects with backoff and subscribes
//     again. Buy and sell each land when that side's own time is newer.
//     One side being ahead does not drop the other. While a pipeline is
//     degraded, that kind is ignored and a REST snapshot is read.
//   - More than 200 streams: both kinds stay on the largest holdings and
//     the rest wait for the REST refresh.
//   - --watch on a terminal takes one screen and rewrites only the lines
//     that changed. j and k, and J and K, scroll the asset rows one line
//     when the book is taller than the screen. The header and the status
//     line stay put. At the top, k does nothing. At the bottom, j does
//     nothing. A book that already fits does not scroll. Quit prints the
//     full book once. A pipe or TERM=dumb prints the whole frame.
//   - JSON carries signed percents and full addresses, and no glyphs.
package holdings
