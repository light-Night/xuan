// The pairing illustration is entirely local, including the laptop wallpaper.
export function PairArt() {
  return <svg className="pair-art" viewBox="0 0 560 430" aria-hidden="true">
    <defs>
      <linearGradient id="sky" x2=".4" y2="1">
        <stop stopColor="#a1dacc" /><stop offset="1" stopColor="#fffbea" />
      </linearGradient>
      <linearGradient id="ridge" x2=".3" y2="1">
        <stop stopColor="#1d897c" /><stop offset="1" stopColor="#a0ddc3" />
      </linearGradient>
      <linearGradient id="deep" x2=".6" y2="1">
        <stop stopColor="#48ad95" /><stop offset="1" stopColor="#115a55" />
      </linearGradient>
      <linearGradient id="silver">
        <stop stopColor="#e0ebe7" /><stop offset=".46" stopColor="#a6bbb6" />
        <stop offset=".58" stopColor="#f6faf7" /><stop offset="1" stopColor="#a1b5b2" />
      </linearGradient>
      <linearGradient id="aluminium" x2="0" y2="1">
        <stop stopColor="#b1c5bf" /><stop offset="1" stopColor="#f8fffa" />
      </linearGradient>
      <filter id="blur" x="-50%" width="200%" y="-80%" height="260%">
        <feGaussianBlur stdDeviation="12" />
      </filter>
      <clipPath id="screen"><rect width="277" height="174" rx="6" /></clipPath>
      <path id="glint" d="M0 -13Q1 0 11 0Q1 1 0 13Q-1 1 -11 0Q-1 0 0 -13Z" />
    </defs>
    <g fill="none" stroke="#86b8aa" strokeDasharray="3 6">
      <ellipse cx="275" cy="220" rx="263" ry="113" transform="rotate(-17 275 220)" />
      <ellipse cx="268" cy="216" rx="226" ry="161" transform="rotate(19 268 216)" opacity=".5" />
    </g>
    <use href="#glint" x="425" y="76" fill="#edac5c" />
    <use href="#glint" x="38" y="167" fill="#52aa92" />
    <use href="#glint" x="486" y="117" fill="#84b8a2" />
    <circle cx="53" cy="309" r="4" fill="#80c8ab" />
    <circle cx="346" cy="66" r="4" fill="#5cae96" />
    <circle cx="502" cy="220" r="3" fill="#edac5c" />
    <ellipse cx="236" cy="337" rx="177" ry="33" filter="url(#blur)" opacity=".21" fill="#276454" />
    <g transform="matrix(.97 .165 -.07 .98 100 41)">
      <rect x="-11" y="-10" width="296" height="197" rx="13" fill="url(#silver)" />
      <rect x="-7" y="-7" width="291" height="190" rx="10" fill="#1a3535" />
      <g clipPath="url(#screen)">
        <rect width="277" height="174" fill="url(#sky)" />
        <circle cx="187" cy="75" r="32" fill="#ffcd88" />
        <path fill="#86c4b4" d="M0 65Q38 55 72 87T151 96T221 102T280 84V178H0Z" />
        <path fill="url(#ridge)" d="M0 87C73 109 96 66 142 97S228 127 280 61V178H0Z" />
        <path fill="url(#deep)" d="M0 67C65 75 60 114 136 117S225 117 280 84V178H0Z" />
        <path fill="#0f5953" d="M0 136Q45 105 108 139T220 143T280 116V178H0Z" />
        {Array.from({ length: 11 }, (_, i) =>
          <path key={i} transform={`translate(0 ${i * 4})`} stroke="#cefff1" opacity=".20" fill="none"
            d="M0 71C65 79 60 118 136 121S225 121 280 88" />)}
        <path fill="#1a3535" d="M117 0h43v2q0 4-5 4h-33q-5 0-5-4Z" />
      </g>
    </g>
    <g transform="matrix(.97 .165 -.77 .59 80 217)">
      <rect x="0" y="7" width="295" height="110" rx="9" fill="url(#silver)" />
      <rect width="295" height="110" rx="7" fill="url(#aluminium)" stroke="#9db7b1" />
      <rect x="16" y="8" width="262" height="56" rx="4" fill="#718c88" />
      {Array.from({ length: 5 }, (_, i) =>
        <path key={i} d={`M19 ${14 + i * 11}h255`} fill="none" stroke="#284341"
          strokeWidth="9" strokeDasharray="15 2" />)}
      <rect x="92" y="70" width="111" height="33" rx="4" fill="#dce7e2" stroke="#9eb7b2" />
    </g>
    <ellipse cx="425" cy="371" rx="58" ry="16" fill="#12594d" filter="url(#blur)" opacity=".28" />
    <g transform="matrix(.97 -.23 .05 1 368 184)">
      <rect x="-5" y="-4" width="108" height="207" rx="19" fill="url(#silver)" />
      <rect width="104" height="203" rx="17" fill="#183737" />
      <rect x="4" y="4" width="96" height="195" rx="14" fill="#f5fffb" />
      <rect x="35" y="9" width="34" height="8" rx="4" fill="#183737" />
      <circle cx="52" cy="95" r="34" fill="#ddf4ee" />
      <circle cx="52" cy="95" r="25" fill="url(#deep)" />
      <path d="m40 95 8 8 16-17" fill="none" stroke="white" strokeWidth="5"
        strokeLinecap="round" strokeLinejoin="round" />
      <rect x="33" y="190" width="38" height="3" rx="1.5" fill="#183737" />
    </g>
    <g transform="translate(391 143) rotate(-8)" fill="none" stroke="#167665"
      strokeWidth="5" strokeLinecap="round">
      <path d="M-12 2Q0-8 12 2M-21-8Q0-24 21-8M0 11h.1" />
    </g>
  </svg>
}
