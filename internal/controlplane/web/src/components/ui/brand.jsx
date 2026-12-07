// ForgeStruck's lock-up (brand/export), in place of Machinist's mark and name.
// The lock-up is the brand's own file, never re-typeset (brand/README.md).
import lockup from "./forgestruck-lockup-on-dark.svg";

export function Brand() {
  return (
    <div className="brand">
      <img className="brand-lockup" src={lockup} alt="ForgeStruck" />
      <span className="brand-caption">Factory</span>
    </div>
  );
}
