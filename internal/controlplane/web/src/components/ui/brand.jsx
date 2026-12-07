// ForgeStruck's Factory lock-up: the mark and the wordmark with FACTORY tucked
// after the g, built by brand/scripts (build-wordmark.py, build-exports.py) as
// the product lock-ups are. The brand's own file, never re-typeset.
import lockup from "./forgestruck-lockup-on-dark.svg";

export function Brand() {
  return (
    <div className="brand">
      <img className="brand-lockup" src={lockup} alt="ForgeStruck Factory" />
    </div>
  );
}
