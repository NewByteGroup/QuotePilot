"""HTML and PDF rendering for one validated quote render request.

The template consumes only the sell-side pinned payload
(``commercial_groups``): costs, BRL totals, FX rates and internal flags
never reach the document context (RFC-001 §5/6). Jinja autoescape and
StrictUndefined are non-negotiable — tenant content is untrusted text,
and a missing key must fail loudly instead of rendering a blank.

No branded asset is ever fetched: the URL fetcher is built with every
protocol denied, so the PDF cannot phone home through a url() the
template or CSS smuggles in.
"""

import re
from decimal import Decimal

from jinja2 import Environment, PackageLoader, StrictUndefined

from render.models import RenderRequest

_DEFAULT_ACCENT = "#14314F"
_NUMBER_SEPARATORS = str.maketrans(",.", ".,")
_BRAND_COLOR = re.compile(r"#[0-9a-fA-F]{6}")

_TEMPLATES = Environment(
    loader=PackageLoader("render"), autoescape=True, undefined=StrictUndefined
)


def _money(value: str, currency: str) -> str:
    """Format a pinned decimal string for display (pt-BR separators)."""
    label = "R$" if currency == "BRL" else currency
    return f"{label} {format(Decimal(value), ',.2f').translate(_NUMBER_SEPARATORS)}"


def _brand_color(value: object) -> str:
    """Accept only a literal #rrggbb accent; anything else falls back."""
    if isinstance(value, str) and _BRAND_COLOR.fullmatch(value):
        return value
    return _DEFAULT_ACCENT


_TEMPLATES.filters["money"] = _money


def quote_html(request: RenderRequest) -> str:
    """Render the quote document HTML for one validated request.

    Example:
        >>> html = quote_html(RenderRequest.model_validate(payload))
    """
    return _TEMPLATES.get_template("quote.html").render(
        quote=request.quote.model_dump(
            include={
                "pricing_envelope_version",
                "quote_number",
                "version",
                "quote_date",
                "valid_until",
                "modal",
                "direction",
                "incoterm",
                "origin_locode",
                "dest_locode",
                "equipment_or_unit",
                "commercial_groups",
                "total_usd",
            }
        ),
        org=request.org,
        brand=_brand_color(request.branding.get("primary_color")),
    )


def render_pdf(request: RenderRequest) -> bytes:
    """Render the quote to a checked PDF payload (magic + size bound).

    WeasyPrint and its native dependencies load lazily so importing the
    server never pays the shared-library cost.

    Example:
        >>> pdf = render_pdf(RenderRequest.model_validate(payload))
    """
    from weasyprint import HTML  # type: ignore[import-untyped]
    from weasyprint.urls import URLFetcher  # type: ignore[import-untyped]

    pdf = HTML(
        string=quote_html(request), url_fetcher=URLFetcher(allowed_protocols=())
    ).write_pdf()
    if not isinstance(pdf, bytes) or not pdf.startswith(b"%PDF") or len(pdf) > 16 << 20:
        raise ValueError("quote renderer produced an invalid PDF")
    return pdf
